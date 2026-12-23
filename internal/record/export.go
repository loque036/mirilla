package record

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	exportPrefix  = "export_"
	exportKept    = 30 * time.Minute // a finished file waits this long for its download
	exportIgnored = 2 * time.Minute  // nobody asks any more: the page was closed
	exportsAtOnce = 5                // waiting and running, for all users together
	longestExport = 70 * time.Minute
	seam          = 2 * time.Second // files this close together are one recording
)

var (
	ErrBusy    = errors.New("too many downloads at once")
	ErrNothing = errors.New("nothing was recorded then")
)

// Font draws the clock.
var Font = "/usr/share/fonts/dejavu/DejaVuSans.ttf"

// Export is a video that is made for a download: a part of a recording, with
// or without the clock drawn in.
type Export struct {
	ID    string
	Owner string
	Name  string // for the downloaded file

	path   string // without the extension
	stop   context.CancelFunc
	done   float64 // from 0 to 1
	err    error
	ready  bool
	asked  time.Time // when somebody last wanted to know about it
	pieces []Clip
	from   int64
	length time.Duration
}

// Request says what to put into an export. Times are in milliseconds.
type Request struct {
	Owner, Camera, Name string // Name is the camera's
	Zone                *time.Location
	From, To            int64
	Clock               string // left, right or off
}

// pieces finds the files that hold a period, up to the first interruption.
func pieces(list []Clip, from, to int64) []Clip {
	var out []Clip
	for _, c := range list {
		end := c.Start + c.Length
		switch {
		case end <= from || c.Start >= to:
		case c.Start <= from: // files may overlap a little: the later one counts
			out = []Clip{c}
		case len(out) == 0:
			out = append(out, c)
		default:
			last := out[len(out)-1]
			covered := last.Start + last.Length
			if c.Start-covered > seam.Milliseconds() || to-covered < 200 {
				return out
			}
			out = append(out, c)
		}
	}
	return out
}

// StartExport begins to make a video. Ask with Export how far it is.
func (l *Library) StartExport(r Request) (string, error) {
	list := l.Clips(r.Camera, time.UnixMilli(r.From), time.UnixMilli(r.To))
	found := pieces(list, r.From, r.To)
	if len(found) == 0 {
		return "", ErrNothing
	}
	last := found[len(found)-1]
	from, to := max(r.From, found[0].Start), min(r.To, last.Start+last.Length)
	id := rand.Text()
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Hour)
	e := &Export{
		ID: id, Owner: r.Owner, Name: fileName(r.Name) + "-" + time.UnixMilli(from).In(r.Zone).Format("20060102_150405") + ".mp4",
		path: filepath.Join(l.dir, "unfinished", exportPrefix+id), stop: stop, asked: time.Now(),
		pieces: found, from: from, length: min(time.Duration(to-from)*time.Millisecond, longestExport),
	}
	l.mu.Lock()
	running := 0
	for _, x := range l.exports {
		if !x.ready && x.err == nil {
			running++
		}
	}
	if running >= exportsAtOnce {
		l.mu.Unlock()
		stop()
		return "", ErrBusy
	}
	l.exports[id] = e
	l.mu.Unlock()

	go func() {
		defer stop()
		err := l.export(ctx, e, r.Clock, r.Zone)
		os.Remove(e.path + ".txt")
		os.Remove(e.path + ".list")
		l.mu.Lock()
		defer l.mu.Unlock()
		if err != nil {
			os.Remove(e.path + ".mp4")
			if ctx.Err() == nil {
				slog.Error("making a download", "err", err)
			}
			e.err = err
			return
		}
		if l.exports[id] != e { // cancelled at the last moment
			os.Remove(e.path + ".mp4")
			return
		}
		e.ready, e.done = true, 1
	}()
	return id, nil
}

// Export tells how far an export is, and where the file is once it is ready.
func (l *Library) Export(owner, id string) (done float64, name, file string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.exports[id]
	if e == nil || e.Owner != owner {
		return 0, "", "", os.ErrNotExist
	}
	e.asked = time.Now()
	if e.ready {
		file = e.path + ".mp4"
	}
	return e.done, e.Name, file, e.err
}

// DropExport stops an export or removes its file.
func (l *Library) DropExport(owner, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.exports[id]; e != nil && e.Owner == owner {
		l.dropExport(e)
	}
}

func (l *Library) dropExport(e *Export) {
	e.stop()
	delete(l.exports, e.ID)
	if e.ready {
		os.Remove(e.path + ".mp4")
	}
}

// tidyExports removes what nobody is waiting for any more, or everything.
func (l *Library) tidyExports(all bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.exports {
		wait := exportIgnored
		if e.ready {
			wait = exportKept
		}
		if all || time.Since(e.asked) > wait {
			l.dropExport(e)
		}
	}
}

// clockFilter draws the time into the picture. The text goes into a file, which
// spares it one round of escaping. start is when the video begins.
func clockFilter(start time.Time, side, textFile string) (text, filter string) {
	_, shift := start.Zone()
	text = fmt.Sprintf(`%%{pts:gmtime:%d:%%d/%%m/%%Y %%H\:%%M\:%%S}`, start.Unix()+int64(shift))
	x := "h/45"
	if side == "right" {
		x = "w-tw-h/45"
	}
	part := float64(start.Nanosecond()) / 1e9
	return text, fmt.Sprintf("setpts=PTS+%.3f/TB,drawtext=fontfile=%s:textfile=%s:fontsize=h/27:fontcolor=white:x=%s:y=h/45:box=1:boxcolor=black@0.7:boxborderw=8,setpts=PTS-%.3f/TB,format=yuv420p",
		part, Font, textFile, x, part)
}

func (l *Library) export(ctx context.Context, e *Export, clock string, zone *time.Location) error {
	select {
	case l.making <- struct{}{}:
		defer func() { <-l.making }()
	case <-ctx.Done():
		return ctx.Err()
	}
	var list strings.Builder
	list.WriteString("ffconcat version 1.0\n")
	for i, c := range e.pieces {
		path, err := filepath.Abs(l.path(c))
		if err != nil {
			return err
		}
		fmt.Fprintf(&list, "file '%s'\n", strings.ReplaceAll(path, "'", `'\''`))
		length := c.Length
		if i+1 < len(e.pieces) { // keeps the clock right across a small gap
			length = max(length, e.pieces[i+1].Start-c.Start)
		}
		fmt.Fprintf(&list, "duration %.3f\n", float64(length)/1000)
	}
	if err := os.WriteFile(e.path+".list", []byte(list.String()), 0o600); err != nil {
		return err
	}
	base := filepath.Base(e.path)
	seconds := func(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }
	args := []string{"-n", "10", "ffmpeg", "-hide_banner", "-loglevel", "error", "-nostdin", "-progress", "pipe:1", "-nostats", "-threads", "2",
		"-ss", seconds(time.Duration(e.from-e.pieces[0].Start) * time.Millisecond), "-f", "concat", "-safe", "0", "-i", base + ".list",
		"-t", seconds(e.length), "-map", "0:v:0", "-map", "0:a:0?", "-map_metadata", "-1"}
	v, err := inspect(ctx, l.path(e.pieces[0]))
	if err != nil {
		return err
	}
	if clock == "off" {
		args = append(args, "-c", "copy")
		if v.codec == "hevc" {
			args = append(args, "-tag:v", "hvc1")
		}
	} else {
		text, filter := clockFilter(time.UnixMilli(e.from).In(zone), clock, base+".txt")
		if err := os.WriteFile(e.path+".txt", []byte(text), 0o600); err != nil {
			return err
		}
		// Converting can't add detail, so the file needn't get much bigger. H.264
		// takes about twice the room of H.265.
		var size, length int64
		for _, c := range e.pieces {
			size, length = size+c.Size, length+c.Length
		}
		rate := size * 8000 / max(length, 1) * 5 / 4
		if v.codec == "hevc" {
			rate *= 2
		}
		rate = max(rate, 500_000)
		args = append(args, "-vf", filter, "-fps_mode", "passthrough", "-c:v", "libx264", "-preset", "veryfast", "-crf", "22",
			"-maxrate", strconv.FormatInt(rate, 10), "-bufsize", strconv.FormatInt(2*rate, 10), "-threads", "2", "-c:a", "copy")
	}
	cmd := exec.CommandContext(ctx, "nice", append(args, "-movflags", "+faststart", "-y", base+".mp4")...)
	cmd.Dir = filepath.Dir(e.path)
	cmd.WaitDelay = 2 * time.Second
	var problem tail
	cmd.Stderr = &problem
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	for lines := bufio.NewScanner(out); lines.Scan(); {
		us, ok := strings.CutPrefix(lines.Text(), "out_time_us=")
		if n, err := strconv.ParseInt(us, 10, 64); ok && err == nil {
			l.mu.Lock()
			e.done = min(max(float64(n)/float64(e.length.Microseconds()), e.done), 0.99)
			l.mu.Unlock()
		}
	}
	io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, &problem)
	}
	return nil
}
