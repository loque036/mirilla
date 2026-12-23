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
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

// Clip is one recording. Times are in milliseconds.
type Clip struct {
	Camera string `json:"camera"`
	Start  int64  `json:"start"`
	Length int64  `json:"length"`
	Size   int64  `json:"size"`
	// Always means it was recorded without waiting for movement. Moves says
	// from when to when something did move, counted from the start.
	Always bool       `json:"always,omitempty"`
	Moves  [][2]int64 `json:"moves,omitempty"`
	File   string     `json:"-"` // inside the library's folder
}

// Library is the folder with the recordings, named for people to browse:
//
//	terraza_1/2026-12-23/terraza_1-20261223_233506.mp4
//	.pictures/terraza_1/2026-12-23/terraza_1-20261223_233506.jpg
//	clips.jsonl, the list of all clips
//	unfinished/<camera ID>_<start>.ts while it is being recorded, and .json
//	with what is known about it
//
// The time in a file's name is the camera's, the folder's date the server's.
// Every video also carries its camera, start and movement inside, so a lost list
// can be put together again.
type Library struct {
	dir    string
	slots  chan struct{} // how many clips are finished at the same time
	views  chan struct{} // how many previews are made at the same time
	making chan struct{} // how many downloads are made at the same time

	device  atomic.Pointer[string] // the graphics chip for smaller videos; empty without one
	waiting atomic.Int32           // clips being finished or waiting for it

	mu      sync.Mutex
	clips   map[string][]Clip // per camera, oldest first
	used    int64
	lines   int // in the list, removed clips included
	loaded  bool
	full    bool
	exports map[string]*Export
}

const listName = "clips.jsonl"

// pictures is a hidden folder, so people browsing only see videos.
const pictures = ".pictures"

// line is one clip in the list.
type line struct {
	Clip
	File string `json:"file"`
}

var cameraID = regexp.MustCompile(`^cam_[0-9a-f]+$`)

func OpenLibrary(dir string) (*Library, error) {
	if err := os.MkdirAll(filepath.Join(dir, "unfinished"), 0o700); err != nil {
		return nil, err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "unfinished", exportPrefix+"*"))
	for _, f := range old { // downloads nobody can ask for any more
		os.Remove(f)
	}
	return &Library{dir: dir, slots: make(chan struct{}, 2), views: make(chan struct{}, 2), making: make(chan struct{}, 1), clips: map[string][]Clip{}, exports: map[string]*Export{}}, nil
}

func (l *Library) path(c Clip) string { return filepath.Join(l.dir, c.File) }

// picture is where a clip's picture is kept.
func (l *Library) picture(c Clip) string {
	return filepath.Join(l.dir, pictures, picturePath(c.File))
}

// picturePath is where a picture waits next to an unfinished video. Older
// versions of Mirilla left it there for good.
func picturePath(video string) string { return strings.TrimSuffix(video, ".mp4") + ".jpg" }

// fileName turns a camera's name into one that works in every file system.
func fileName(camera string) string {
	words := strings.FieldsFunc(strings.ToLower(camera), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	return cmp.Or(strings.Join(words, "_"), "camera")
}

// place moves a finished video and its picture to where they belong and adds
// them to the library. Two cameras may share a name, and an hour repeats when
// winter time begins, so a taken name gets a number.
func (l *Library) place(c Clip, video, camera string, zone *time.Location) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	at := time.UnixMilli(c.Start)
	name := fileName(camera)
	folder := filepath.Join(name, at.Format(time.DateOnly))
	if err := os.MkdirAll(filepath.Join(l.dir, folder), 0o700); err != nil {
		return err
	}
	base := name + "-" + at.In(zone).Format("20060102_150405")
	for n := 1; ; n++ {
		c.File = filepath.Join(folder, base+".mp4")
		if n > 1 {
			c.File = filepath.Join(folder, fmt.Sprintf("%s_%d.mp4", base, n))
		}
		if _, err := os.Lstat(l.path(c)); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return err
		}
	}
	if err := os.Rename(video, l.path(c)); err != nil {
		return err
	}
	if err := l.placePicture(picturePath(video), c); err != nil {
		slog.Warn("no picture for a recording", "err", err)
	}
	l.insert(c)
	if err := l.list(os.O_APPEND, []Clip{c}); err != nil {
		slog.Error("writing the list of recordings", "err", err) // the next start finds the clip
	}
	return nil
}

func (l *Library) placePicture(from string, c Clip) error {
	if err := os.MkdirAll(filepath.Dir(l.picture(c)), 0o700); err != nil {
		return err
	}
	return os.Rename(from, l.picture(c))
}

func (l *Library) insert(c Clip) {
	list := l.clips[c.Camera]
	i, _ := slices.BinarySearchFunc(list, c, byStart)
	l.clips[c.Camera] = slices.Insert(list, i, c)
	l.used += c.Size
}

// list writes clips to the list: added to it with O_APPEND, or as a new one.
func (l *Library) list(how int, clips []Clip) error {
	var b bytes.Buffer
	for _, c := range clips {
		text, err := json.Marshal(line{c, c.File})
		if err != nil {
			return err
		}
		b.Write(append(text, '\n'))
	}
	path := filepath.Join(l.dir, listName)
	if how == os.O_APPEND {
		l.lines += len(clips)
	} else {
		l.lines = len(clips)
		path += ".new"
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|how, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && how != os.O_APPEND {
		err = os.Rename(path, filepath.Join(l.dir, listName))
	}
	return err
}

func (l *Library) rewriteList() error {
	var all []Clip
	for _, list := range l.clips {
		all = append(all, list...)
	}
	slices.SortFunc(all, byStart)
	return l.list(os.O_TRUNC, all)
}

// load finds the recordings that are already there.
func (l *Library) load(ctx context.Context) error {
	files := map[string]bool{}
	err := filepath.WalkDir(l.dir, func(path string, f fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if f.IsDir() && (path == filepath.Join(l.dir, "unfinished") || path == filepath.Join(l.dir, pictures)) {
			return filepath.SkipDir
		}
		if name, err := filepath.Rel(l.dir, path); err == nil && f.Type().IsRegular() && strings.HasSuffix(name, ".mp4") {
			files[name] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	var found []Clip
	b, err := os.ReadFile(filepath.Join(l.dir, listName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for text := range bytes.Lines(b) {
		var x line
		if json.Unmarshal(text, &x) == nil && files[x.File] {
			x.Clip.File = x.File
			found = append(found, x.Clip)
			delete(files, x.File)
		}
	}
	// Not in the list: ask the video itself. Files that aren't Mirilla's stay out.
	for name := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		v, err := inspect(ctx, filepath.Join(l.dir, name))
		if err != nil {
			continue
		}
		c, ok := parseComment(v.comment)
		if s, err := os.Stat(filepath.Join(l.dir, name)); ok && err == nil {
			c.Length, c.Size, c.File = v.length.Milliseconds(), s.Size(), name
			found = append(found, c)
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	known := map[string]bool{} // finished during the search
	for _, list := range l.clips {
		for _, c := range list {
			known[c.File] = true
		}
	}
	for _, c := range found {
		if !known[c.File] {
			if old := picturePath(l.path(c)); exists(old) {
				if err := l.placePicture(old, c); err != nil {
					slog.Warn("moving a picture", "err", err)
				}
			}
			l.insert(c)
		}
	}
	l.loaded = true
	return l.rewriteList()
}

func exists(file string) bool { _, err := os.Lstat(file); return err == nil }

// comment is what a video says about itself.
func comment(c Clip) string {
	s := fmt.Sprintf("mirilla %s %d", c.Camera, c.Start)
	if c.Always {
		s += " always"
		for _, m := range c.Moves {
			s += fmt.Sprintf(" %d-%d", m[0], m[1])
		}
	}
	return s
}

func parseComment(s string) (c Clip, ok bool) {
	f := strings.Fields(s)
	if len(f) < 3 || f[0] != "mirilla" || !cameraID.MatchString(f[1]) {
		return c, false
	}
	c.Camera = f[1]
	var err error
	if c.Start, err = strconv.ParseInt(f[2], 10, 64); err != nil {
		return c, false
	}
	if len(f) > 3 && f[3] == "always" {
		c.Always = true
		for _, x := range f[4:] {
			var m [2]int64
			if n, _ := fmt.Sscanf(x, "%d-%d", &m[0], &m[1]); n == 2 {
				c.Moves = append(c.Moves, m)
			}
		}
	}
	return c, true
}

func byStart(a, b Clip) int { return cmp.Compare(a.Start, b.Start) }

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
	return l.path(list[i]), l.picture(list[i]), true
}

// Preview makes a small picture of one moment in a recording.
func (l *Library) Preview(ctx context.Context, camera string, start int64, at time.Duration) ([]byte, error) {
	l.mu.Lock()
	list := l.clips[camera]
	i, ok := slices.BinarySearchFunc(list, Clip{Start: start}, byStart)
	var c Clip
	if ok {
		c = list[i]
	}
	l.mu.Unlock()
	if !ok {
		return nil, os.ErrNotExist
	}
	select {
	case l.views <- struct{}{}:
		defer func() { <-l.views }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	at = max(min(at, time.Duration(c.Length)*time.Millisecond-time.Second), 0)
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-nostdin", "-threads", "1",
		"-ss", strconv.FormatFloat(at.Seconds(), 'f', 2, 64), "-i", l.path(c), "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "5", "-f", "mjpeg", "pipe:1")
	b, err := cmd.Output()
	if err == nil && len(b) == 0 {
		err = errors.New("no picture")
	}
	return b, err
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
	count := 0
	for _, list := range l.clips {
		count += len(list)
	}
	if l.lines > 2*count+1000 {
		if err := l.rewriteList(); err != nil {
			slog.Error("writing the list of recordings", "err", err)
		}
	}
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
		l.mu.Lock() // no new clip may arrive while an empty folder is removed
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			l.mu.Unlock()
			slog.Error("removing a recording", "err", err)
			continue
		}
		os.Remove(l.picture(c))
		for _, file := range []string{path, l.picture(c)} {
			if day := filepath.Dir(file); os.Remove(day) == nil { // only works once it is empty
				os.Remove(filepath.Dir(day))
			}
		}
		freed += c.Size
		n++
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

// note is what is known about a recording before it is finished.
type note struct {
	Start  int64      `json:"start"`
	Always bool       `json:"always"`
	Moves  [][2]int64 `json:"moves"`
}

func notePath(stream string) string { return strings.TrimSuffix(stream, ".ts") + ".json" }

func writeNote(stream string, n note) error {
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return os.WriteFile(notePath(stream), b, 0o600)
}

// leftovers are recordings a restart or power cut interrupted.
func (l *Library) leftovers() []string {
	files, _ := filepath.Glob(filepath.Join(l.dir, "unfinished", "cam_*.ts"))
	return files
}

// finish turns a recorded stream into an MP4 with a picture. If it fails, the
// stream stays and is tried again at the next start. name and zone are the
// camera's.
func (l *Library) finish(ctx context.Context, file, name string, zone *time.Location, size string) error {
	behind := l.waiting.Add(1) > backlog
	defer l.waiting.Add(-1)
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
		os.Remove(notePath(file))
		return os.Remove(file) // nothing was recorded
	}
	v, err := inspect(ctx, file)
	if err != nil {
		return err
	}
	c := Clip{Camera: base[:i], Start: start, Length: v.length.Milliseconds()}
	pictureAt := 5 * time.Second // about when something moved, if nothing is known
	var known note
	if b, err := os.ReadFile(notePath(file)); err == nil && json.Unmarshal(b, &known) == nil && known.Start > 0 {
		c.Start = known.Start
		if len(known.Moves) > 0 {
			pictureAt = time.Duration(known.Moves[0][0])*time.Millisecond + reaction
		}
		if known.Always { // otherwise all of it is there because of movement
			c.Always = true
			for _, m := range known.Moves { // a camera may drop out while something moves
				if m[1] = min(m[1], c.Length); m[0] < m[1] {
					c.Moves = append(c.Moves, m)
				}
			}
		}
	}
	temp := strings.TrimSuffix(file, ".ts") + ".mp4"
	defer os.Remove(temp)
	defer os.Remove(picturePath(temp))
	extra := []string{"-movflags", "+faststart", "-metadata", "comment=" + comment(c)}
	small := false
	if Sizes[size] > 0 && l.CanSqueeze() && !behind {
		if err := l.squeeze(ctx, file, temp, size, v, extra); err == nil {
			small = true
		} else if ctx.Err() != nil {
			return ctx.Err()
		} else {
			slog.Warn("a recording keeps its original size", "camera", name, "reason", err)
		}
	} else if behind && Sizes[size] > 0 {
		slog.Warn("a recording keeps its original size", "camera", name, "reason", "too many are waiting")
	}
	if !small {
		args := append([]string{"-i", file, "-map", "0", "-c", "copy"}, extra...)
		if v.codec == "hevc" {
			args = append(args, "-tag:v", "hvc1") // the name browsers and phones expect
		}
		if err := ffmpeg(ctx, append(args, "-y", temp)...); err != nil {
			return err
		}
	}
	s, err := os.Stat(temp)
	if err != nil {
		return err
	}
	c.Size = s.Size()
	at := strconv.FormatFloat(max(min(pictureAt, v.length-time.Second), 0).Seconds(), 'f', 2, 64)
	if err := ffmpeg(ctx, "-ss", at, "-i", temp, "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "5", "-update", "1", "-y", picturePath(temp)); err != nil {
		slog.Warn("making a picture", "err", err)
	}
	if err := l.place(c, temp, name, zone); err != nil {
		return err
	}
	os.Remove(notePath(file))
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

type video struct {
	codec, comment string
	width, height  int
	length         time.Duration
}

func inspect(ctx context.Context, file string) (video, error) {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height:format=duration:format_tags=comment", "-of", "json", file)
	var problem tail
	cmd.Stderr = &problem
	out, err := cmd.Output()
	if err != nil {
		return video{}, fmt.Errorf("ffprobe: %w: %s", err, &problem)
	}
	var p struct {
		Streams []struct {
			Codec  string `json:"codec_name"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return video{}, err
	}
	seconds, err := strconv.ParseFloat(p.Format.Duration, 64)
	if err != nil || len(p.Streams) == 0 {
		return video{}, errors.New("the recording has no picture")
	}
	x := p.Streams[0]
	return video{x.Codec, p.Format.Tags["comment"], x.Width, x.Height, time.Duration(seconds * float64(time.Second))}, nil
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

// Add puts a recording made elsewhere into the library.
func (l *Library) Add(c Clip, camera string, zone *time.Location, video, picture []byte) error {
	temp := filepath.Join(l.dir, "unfinished", fmt.Sprintf("%s_%d.mp4", c.Camera, c.Start))
	if err := os.WriteFile(picturePath(temp), picture, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(temp, video, 0o600); err != nil {
		return err
	}
	c.Size = int64(len(video))
	return l.place(c, temp, camera, zone)
}
