// Package record watches cameras for movement and saves what they saw.
package record

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/loque036/mirilla/internal/media"
	"github.com/loque036/mirilla/internal/store"
)

const (
	maxClip    = 5 * time.Minute  // longer movement continues in the next clip
	quiet      = 20 * time.Second // a stream that stays silent this long is dead
	framePace  = 180 * time.Millisecond
	reaction   = time.Second // movement is noticed a little after it starts
	maxWaiting = 64 << 20
)

// Status is what one camera's recorder is doing.
type Status struct {
	// State is connecting, ready, recording, or a problem: codec or disk.
	State string `json:"state"`
	// Level is the movement right now. At 1 it is enough to record.
	Level float64 `json:"level"`
}

type Recorder struct {
	Library  *Library
	cameras  func() []store.Camera
	settings func() store.Recording

	running sync.WaitGroup // recorders, and clips being finished

	mu      sync.Mutex
	ctx     context.Context // nil until Run
	workers map[string]*worker
}

func New(l *Library, st *store.Store) *Recorder {
	return &Recorder{Library: l, cameras: st.Cameras, settings: st.Recording, workers: map[string]*worker{}}
}

// Run records until ctx ends.
func (r *Recorder) Run(ctx context.Context) {
	left := r.Library.leftovers()
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()
	r.Sync()
	r.running.Go(func() {
		if err := r.Library.load(ctx); err != nil {
			slog.Error("reading the recordings", "err", err)
			return
		}
		for _, file := range left {
			r.finish(file, time.Duration(r.settings().Before)*time.Second)
		}
	})
	for tick := time.NewTicker(time.Minute); ; {
		r.Library.tidy(time.Now().AddDate(0, 0, -r.settings().Days))
		select {
		case <-tick.C:
			continue
		case <-ctx.Done():
		}
		break
	}
	r.mu.Lock()
	r.ctx = nil
	r.workers = map[string]*worker{}
	r.mu.Unlock()
	r.running.Wait()
}

func (r *Recorder) finish(file string, pictureAt time.Duration) {
	r.mu.Lock()
	ctx := r.ctx
	r.mu.Unlock()
	if ctx == nil || ctx.Err() != nil {
		return // stopping: this is done at the next start
	}
	name, zone := "", time.Local
	for _, c := range r.cameras() {
		if strings.HasPrefix(filepath.Base(file), c.ID+"_") {
			name = c.Name
			if z, err := time.LoadLocation(c.TZ); err == nil {
				zone = z
			}
		}
	}
	if err := r.Library.finish(ctx, file, name, zone, pictureAt); err != nil && ctx.Err() == nil {
		slog.Error("finishing a recording", "err", err)
	}
}

// Sync starts and stops recorders after a change to the cameras.
func (r *Recorder) Sync() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx == nil || r.ctx.Err() != nil {
		return
	}
	wanted := map[string]bool{}
	for _, c := range r.cameras() {
		if !c.Record {
			continue
		}
		wanted[c.ID] = true
		key := media.Source(c, false) + "\n" + media.Source(c, true)
		if w := r.workers[c.ID]; w != nil {
			w.sensitivity.Store(int32(c.Sensitivity))
			if w.key == key {
				continue
			}
			w.stop()
		}
		ctx, stop := context.WithCancel(r.ctx)
		w := &worker{r: r, camera: c, key: key, stop: stop}
		w.sensitivity.Store(int32(c.Sensitivity))
		r.workers[c.ID] = w
		r.running.Go(func() { w.run(ctx) })
	}
	for id, w := range r.workers {
		if !wanted[id] {
			w.stop()
			delete(r.workers, id)
		}
	}
}

// Status reports on the cameras that are set to record.
func (r *Recorder) Status() map[string]Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]Status{}
	for id, w := range r.workers {
		out[id] = w.status()
	}
	return out
}

// worker records one camera with two FFmpeg processes: one passes on the
// original video, the other turns the low-resolution one into small pictures.
type worker struct {
	r           *Recorder
	camera      store.Camera
	key         string
	stop        context.CancelFunc
	sensitivity atomic.Int32

	mu          sync.Mutex
	arriving    bool // video is coming in
	watching    bool // pictures are coming in
	recording   bool
	problem     string
	level       float64
	from, until time.Time // what to save because of the latest movement

	// Only used by the goroutine that receives the video.
	waiting []chunk // the last seconds, in case something moves
	clip    *openClip
}

type openClip struct {
	file      *os.File
	start     time.Time
	pictureAt time.Duration
}

func (w *worker) set(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (w *worker) status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := Status{State: "ready", Level: w.level}
	switch {
	case w.problem != "":
		s.State = w.problem
	case w.recording:
		s.State = "recording"
	case !w.arriving || !w.watching:
		s.State = "connecting"
	}
	return s
}

func (w *worker) run(ctx context.Context) {
	if v := w.camera.Info.Video; v != "h264" && v != "hevc" {
		w.set(func() { w.problem = "codec" })
		<-ctx.Done()
		return
	}
	var both sync.WaitGroup
	both.Go(func() { w.keep(ctx, "recording", w.receive) })
	both.Go(func() { w.keep(ctx, "motion detection", w.watch) })
	both.Wait()
}

// keep starts something again whenever it stops.
func (w *worker) keep(ctx context.Context, what string, do func(context.Context) error) {
	wait := time.Second
	quietly := false
	pause := time.Duration(rand.Int64N(int64(2 * time.Second))) // not all cameras at once
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		start := time.Now()
		err := do(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			wait, quietly = time.Second, false
		}
		if !quietly { // a camera that is off would fill the log
			slog.Warn(what+" stopped, trying again", "camera", w.camera.Name, "err", err)
			quietly = true
		}
		pause = wait
		wait = min(wait*2, 30*time.Second)
	}
}

func (w *worker) source(sub bool) []string {
	return []string{"-rtsp_transport", "tcp", "-timeout", "15000000", "-i", "rtsp://" + media.RTSPAddr + "/" + media.StreamName(w.camera.ID, sub)}
}

// pipe runs FFmpeg and reads what it produces. It gives up on silence.
func pipe(ctx context.Context, args []string, use func(io.Reader) error) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(ctx, "ffmpeg", append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, args...)...)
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
	silence := time.AfterFunc(quiet, stop)
	defer silence.Stop()
	err = use(readFunc(func(p []byte) (int, error) {
		n, err := out.Read(p)
		if n > 0 {
			silence.Reset(quiet)
		}
		return n, err
	}))
	stop()
	cmd.Wait()
	if s := problem.String(); s != "" && errors.Is(err, io.EOF) {
		return errors.New(media.Redact(s))
	}
	return err
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

/* movement */

func (w *worker) watch(ctx context.Context) error {
	sub := w.camera.Sub != ""
	info := w.camera.Info
	if sub {
		info = w.camera.SubInf
	}
	height := 90
	if info.Width > 0 && info.Height > 0 {
		height = min(max(frameWidth*info.Height/info.Width, 40), 320)
	}
	args := append([]string{"-threads", "1"}, w.source(sub)...)
	args = append(args, "-map", "0:v:0", "-vf", "scale="+strconv.Itoa(frameWidth)+":"+strconv.Itoa(height)+":flags=area,format=gray",
		"-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1")
	defer w.set(func() { w.watching, w.level = false, 0 })
	return pipe(ctx, args, func(in io.Reader) error {
		d := newDetector(frameWidth, height)
		picture := make([]byte, frameWidth*height)
		var last time.Time
		for {
			if _, err := io.ReadFull(in, picture); err != nil {
				return err
			}
			now := time.Now()
			if now.Sub(last) < framePace {
				continue
			}
			last = now
			level, moving := d.frame(picture, int(w.sensitivity.Load()))
			w.set(func() {
				w.watching = true
				w.level = max(level, w.level*0.8) // falls slowly, so that people can see it
			})
			if moving {
				w.moved(now)
			}
		}
	})
}

func (w *worker) moved(now time.Time) {
	s := w.r.settings()
	w.mu.Lock()
	defer w.mu.Unlock()
	if now.After(w.until) {
		w.from = now.Add(-time.Duration(s.Before)*time.Second - reaction)
	}
	w.until = now.Add(time.Duration(s.After) * time.Second)
}

/* video */

func (w *worker) receive(ctx context.Context) error {
	args := append(w.source(false), "-map", "0:v:0", "-c:v", "copy", "-bsf:v", "dump_extra=freq=keyframe")
	switch w.camera.Info.Audio {
	case "":
	case "aac":
		args = append(args, "-map", "0:a:0?", "-c:a", "copy")
	default:
		args = append(args, "-map", "0:a:0?", "-c:a", "aac", "-b:a", "48k")
	}
	args = append(args, "-max_interleave_delta", "1000000", "-flush_packets", "1", "-muxdelay", "0", "-muxpreload", "0", "-f", "mpegts", "pipe:1")
	defer func() {
		w.closeClip()
		w.waiting = nil
		w.set(func() { w.arriving = false })
	}()
	return pipe(ctx, args, func(in io.Reader) error {
		return split(in, time.Now, w.add)
	})
}

// add saves the next piece of video if something is moving, or else keeps it in
// memory for a few seconds.
func (w *worker) add(head []byte, c chunk) {
	var from, until time.Time
	w.set(func() { w.arriving, from, until = true, w.from, w.until })
	if w.clip != nil {
		if c.at.After(until) {
			w.closeClip()
		} else {
			if c.at.Sub(w.clip.start) >= maxClip {
				w.closeClip()
				w.openClip(head, c.at, 0)
			}
			if w.clip != nil {
				w.write(c.data)
				return
			}
		}
	}
	w.waiting = append(w.waiting, c)
	if !c.end.Before(from) && !c.at.After(until) {
		w.forget(from)
		start := w.waiting[0].at
		w.openClip(head, start, from.Sub(start)+time.Duration(w.r.settings().Before)*time.Second+reaction)
		if w.clip != nil {
			for _, x := range w.waiting {
				w.write(x.data)
			}
			w.waiting = nil
			return
		}
	}
	w.forget(c.end.Add(-time.Duration(w.r.settings().Before)*time.Second - reaction))
}

// forget drops waiting video that ended before a time, but never the newest.
func (w *worker) forget(before time.Time) {
	size := 0
	for _, c := range w.waiting {
		size += len(c.data)
	}
	n := 0
	for n < len(w.waiting)-1 && (w.waiting[n].end.Before(before) || size > maxWaiting) {
		size -= len(w.waiting[n].data)
		n++
	}
	w.waiting = slices.Delete(w.waiting, 0, n)
}

func (w *worker) openClip(head []byte, start time.Time, pictureAt time.Duration) {
	if w.r.Library.isFull() {
		w.set(func() { w.problem = "disk" })
		return
	}
	f, err := os.OpenFile(w.r.Library.unfinished(w.camera.ID, start), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err == nil {
		if _, err = f.Write(head); err != nil {
			f.Close()
		}
	}
	if err != nil {
		w.failed(err)
		return
	}
	w.clip = &openClip{f, start, max(pictureAt, 0)}
	w.set(func() { w.recording, w.problem = true, "" })
}

func (w *worker) write(b []byte) {
	if w.clip == nil {
		return
	}
	if _, err := w.clip.file.Write(b); err != nil {
		w.failed(err)
		w.closeClip()
	}
}

func (w *worker) failed(err error) {
	first := false
	w.set(func() { first, w.problem = w.problem == "", "disk" })
	if first {
		slog.Error("can't write the recording", "camera", w.camera.Name, "err", strings.TrimSpace(err.Error()))
	}
}

func (w *worker) closeClip() {
	c := w.clip
	if c == nil {
		return
	}
	w.clip = nil
	w.set(func() { w.recording = false })
	if err := c.file.Close(); err != nil {
		w.failed(err)
	}
	w.r.running.Go(func() { w.r.finish(c.file.Name(), c.pictureAt) })
}
