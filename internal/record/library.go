package record

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Clip is one recording. Times are in milliseconds.
type Clip struct {
	Camera string `json:"camera"`
	Start  int64  `json:"start"`
	Length int64  `json:"length"`
	Size   int64  `json:"size"`
}

// Library is the folder with the recordings. There is no database: the name of
// a file says when it starts and how long it is.
//
//	<camera>/2026-12-23/20261223T140509.250Z_32000.mp4, and .jpg for its picture
//	unfinished/<camera>_<start>.ts while it is being recorded
type Library struct {
	dir   string
	slots chan struct{} // how many clips are finished at the same time

	mu     sync.Mutex
	clips  map[string][]Clip // per camera, oldest first
	used   int64
	loaded bool
	full   bool
}

const stamp = "20060102T150405.000Z"

var cameraID = regexp.MustCompile(`^cam_[0-9a-f]+$`)

func OpenLibrary(dir string) (*Library, error) {
	if err := os.MkdirAll(filepath.Join(dir, "unfinished"), 0o700); err != nil {
		return nil, err
	}
	return &Library{dir: dir, slots: make(chan struct{}, 2), clips: map[string][]Clip{}}, nil
}

func (l *Library) path(c Clip) string {
	at := time.UnixMilli(c.Start).UTC()
	return filepath.Join(l.dir, c.Camera, at.Format(time.DateOnly), fmt.Sprintf("%s_%d.mp4", at.Format(stamp), c.Length))
}

func picturePath(video string) string { return strings.TrimSuffix(video, ".mp4") + ".jpg" }

func parseName(camera, name string) (Clip, bool) {
	at, length, ok := strings.Cut(strings.TrimSuffix(name, ".mp4"), "_")
	start, err := time.Parse(stamp, at)
	ms, err2 := strconv.ParseInt(length, 10, 64)
	return Clip{Camera: camera, Start: start.UnixMilli(), Length: ms}, ok && err == nil && err2 == nil && ms >= 0 && strings.HasSuffix(name, ".mp4")
}

// load finds the recordings that are already there.
func (l *Library) load(ctx context.Context) error {
	found := map[string][]Clip{}
	var used int64
	cameras, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	for _, e := range cameras {
		if !e.IsDir() || !cameraID.MatchString(e.Name()) {
			continue
		}
		err := filepath.WalkDir(filepath.Join(l.dir, e.Name()), func(_ string, f fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || f.IsDir() {
				return err
			}
			if c, ok := parseName(e.Name(), f.Name()); ok {
				if i, err := f.Info(); err == nil {
					c.Size = i.Size()
					used += c.Size
					found[c.Camera] = append(found[c.Camera], c)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, list := range found {
		slices.SortFunc(list, byStart)
	}
	// Clips finished during the search may or may not have been found.
	for camera, list := range l.clips {
		for _, c := range list {
			if i, ok := slices.BinarySearchFunc(found[camera], c, byStart); !ok {
				found[camera] = slices.Insert(found[camera], i, c)
				used += c.Size
			}
		}
	}
	l.clips, l.used, l.loaded = found, used, true
	return nil
}

func byStart(a, b Clip) int { return cmp.Compare(a.Start, b.Start) }

func (l *Library) add(c Clip) {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.clips[c.Camera]
	i, _ := slices.BinarySearchFunc(list, c, byStart)
	l.clips[c.Camera] = slices.Insert(list, i, c)
	l.used += c.Size
}

// Clips returns a camera's recordings that overlap a period, oldest first.
func (l *Library) Clips(camera string, from, to time.Time) []Clip {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Clip
	for _, c := range l.clips[camera] {
		if c.Start < to.UnixMilli() && c.Start+c.Length > from.UnixMilli() {
			out = append(out, c)
		}
	}
	return out
}

// Files returns where a recording and its picture are.
func (l *Library) Files(camera string, start int64) (video, picture string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.clips[camera]
	i, ok := slices.BinarySearchFunc(list, Clip{Start: start}, byStart)
	if !ok {
		return "", "", false
	}
	video = l.path(list[i])
	return video, picturePath(video), true
}

func (l *Library) space() (free, total int64) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(l.dir, &s); err != nil {
		slog.Error("disk space", "err", err)
		return 0, 0
	}
	return int64(s.Bavail) * int64(s.Bsize), int64(s.Blocks) * int64(s.Bsize)
}

// Space is how much the recordings take and how much room is left, in bytes.
func (l *Library) Space() (used, free int64) {
	free, _ = l.space()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.used, free
}

func (l *Library) isFull() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.full
}

// reserve is the room to keep free: 5 % of the disk, between 1 and 20 GB.
func reserve(total int64) int64 { return min(max(total/20, 1<<30), 20<<30) }

// tidy removes recordings older than the given time and, when the disk is
// nearly full, the oldest ones left.
func (l *Library) tidy(before time.Time) {
	l.mu.Lock()
	loaded := l.loaded
	l.mu.Unlock()
	if !loaded {
		return
	}
	n := l.remove(func(c Clip) bool { return c.Start+c.Length < before.UnixMilli() }, 0)
	if n > 0 {
		slog.Info("removed old recordings", "count", n)
	}
	free, total := l.space()
	if total == 0 {
		return // unknown: never delete because of that
	}
	need := reserve(total)
	if free < need {
		if n := l.remove(func(Clip) bool { return true }, need-free); n > 0 {
			slog.Warn("the disk is nearly full: removed the oldest recordings", "count", n)
			free, _ = l.space()
		}
	}
	l.mu.Lock()
	// File systems may take a while to give space back, so only stop when it is really low.
	full := free < need/4
	if full != l.full {
		slog.Warn("recording", "stopped because the disk is full", full)
	}
	l.full = full
	l.mu.Unlock()

	left, _ := os.ReadDir(filepath.Join(l.dir, "unfinished"))
	for _, e := range left {
		if i, err := e.Info(); err == nil && i.ModTime().Before(before) {
			os.Remove(filepath.Join(l.dir, "unfinished", e.Name()))
		}
	}
}

// remove deletes matching recordings, oldest first. With bytes above zero it
// stops once that much is gone.
func (l *Library) remove(match func(Clip) bool, bytes int64) int {
	l.mu.Lock()
	var gone []Clip
	for _, list := range l.clips {
		for _, c := range list {
			if match(c) {
				gone = append(gone, c)
			}
		}
	}
	l.mu.Unlock()
	slices.SortFunc(gone, byStart)
	n, freed := 0, int64(0)
	for _, c := range gone {
		if bytes > 0 && freed >= bytes {
			break
		}
		path := l.path(c)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Error("removing a recording", "err", err)
			continue
		}
		os.Remove(picturePath(path))
		os.Remove(filepath.Dir(path)) // only works once the day is empty
		freed += c.Size
		n++
		l.mu.Lock()
		if i, ok := slices.BinarySearchFunc(l.clips[c.Camera], c, byStart); ok {
			l.clips[c.Camera] = slices.Delete(l.clips[c.Camera], i, i+1)
			l.used -= c.Size
		}
		l.mu.Unlock()
	}
	return n
}

/* finishing clips */

func (l *Library) unfinished(camera string, start time.Time) string {
	return filepath.Join(l.dir, "unfinished", fmt.Sprintf("%s_%d.ts", camera, start.UnixMilli()))
}

// leftovers are recordings a restart or power cut interrupted.
func (l *Library) leftovers() []string {
	files, _ := filepath.Glob(filepath.Join(l.dir, "unfinished", "cam_*.ts"))
	return files
}

// finish turns a recorded stream into an MP4 with a picture. If it fails, the
// stream stays and is tried again at the next start.
func (l *Library) finish(ctx context.Context, file string, pictureAt time.Duration) error {
	select {
	case l.slots <- struct{}{}:
		defer func() { <-l.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	base := strings.TrimSuffix(filepath.Base(file), ".ts")
	i := strings.LastIndexByte(base, '_')
	if i < 0 || !cameraID.MatchString(base[:i]) {
		return errors.New("unknown file")
	}
	start, err := strconv.ParseInt(base[i+1:], 10, 64)
	if err != nil {
		return err
	}
	if s, err := os.Stat(file); err == nil && s.Size() < 10*packetSize {
		return os.Remove(file) // nothing was recorded
	}
	codec, length, err := inspect(ctx, file)
	if err != nil {
		return err
	}
	c := Clip{Camera: base[:i], Start: start, Length: length.Milliseconds()}
	final := l.path(c)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return err
	}
	temp := strings.TrimSuffix(file, ".ts") + ".mp4"
	defer os.Remove(temp)
	args := []string{"-i", file, "-map", "0", "-c", "copy", "-movflags", "+faststart"}
	if codec == "hevc" {
		args = append(args, "-tag:v", "hvc1") // the name browsers and phones expect
	}
	if err := ffmpeg(ctx, append(args, "-y", temp)...); err != nil {
		return err
	}
	s, err := os.Stat(temp)
	if err != nil {
		return err
	}
	c.Size = s.Size()
	at := strconv.FormatFloat(min(pictureAt, length/2).Seconds(), 'f', 2, 64)
	if err := ffmpeg(ctx, "-ss", at, "-i", temp, "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "5", "-update", "1", "-y", picturePath(final)); err != nil {
		slog.Warn("no picture for a recording", "err", err)
	}
	if err := os.Rename(temp, final); err != nil {
		return err
	}
	l.add(c)
	return os.Remove(file)
}

func ffmpeg(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-threads", "1"}, args...)...)
	var problem tail
	cmd.Stderr = &problem
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, &problem)
	}
	return nil
}

func inspect(ctx context.Context, file string) (codec string, length time.Duration, err error) {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name:format=duration", "-of", "json", file)
	var problem tail
	cmd.Stderr = &problem
	out, err := cmd.Output()
	if err != nil {
		return "", 0, fmt.Errorf("ffprobe: %w: %s", err, &problem)
	}
	var p struct {
		Streams []struct {
			Codec string `json:"codec_name"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return "", 0, err
	}
	seconds, err := strconv.ParseFloat(p.Format.Duration, 64)
	if err != nil || len(p.Streams) == 0 {
		return "", 0, errors.New("the recording has no picture")
	}
	return p.Streams[0].Codec, time.Duration(seconds * float64(time.Second)), nil
}

// tail keeps the end of what a program complains about.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if n := len(t.b) - 400; n > 0 {
		t.b = t.b[n:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(bytes.TrimSpace(t.b)) }

// Add puts a finished recording into the library.
func (l *Library) Add(c Clip, video, picture []byte) error {
	path := l.path(c)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(picturePath(path), picture, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(path, video, 0o600); err != nil {
		return err
	}
	c.Size = int64(len(video))
	l.add(c)
	return nil
}
