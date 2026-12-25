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
	// Moving means that the video being saved has movement.
	Moving bool `json:"moving"`
	// Spots are the parts of the picture where something moved just now, also
	// those where it doesn't count.
	Spots store.Mask `json:"spots,omitempty"`
}

type Recorder struct {
	Library  *Library
	cameras  func() []store.Camera
	settings func() store.Recording

	running sync.WaitGroup // recorders, and clips being finished

	mu      sync.Mutex
	ctx     context.Context // nil until Run
	workers map[string]*worker

	album album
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
		device := findEncoder(ctx)
		r.Library.device.Store(&device)
	})
	r.running.Go(func() {
		if err := r.Library.load(ctx); err != nil {
			slog.Error("reading the recordings", "err", err)
			return
		}
		for _, file := range left {
			r.finish(file)
		}
	})
	defer r.Library.tidyExports(true)
	for tick := time.NewTicker(time.Minute); ; {
		r.Library.tidyExports(false)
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

func (r *Recorder) finish(file string) {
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
	if err := r.Library.finish(ctx, file, name, zone, r.settings().Size); err != nil && ctx.Err() == nil {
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
			w.always.Store(c.Always)
			w.mask.Store(&c.Mask)
			if w.key == key {
				continue
			}
			w.stop()
		}
		ctx, stop := context.WithCancel(r.ctx)
		w := &worker{r: r, camera: c, key: key, stop: stop}
		w.sensitivity.Store(int32(c.Sensitivity))
		w.always.Store(c.Always)
		w.mask.Store(&c.Mask)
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

// Moved counts something else, such as a doorbell, as movement.
func (r *Recorder) Moved(id string) {
	r.mu.Lock()
	w := r.workers[id]
	r.mu.Unlock()
	if w != nil {
		w.moved(time.Now())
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
	always      atomic.Bool // record without movement too
	mask        atomic.Pointer[store.Mask]

	mu          sync.Mutex
	arriving    bool // video is coming in
	watching    bool // pictures are coming in
	recording   bool
	problem     string
	level       float64
	from, until time.Time // what to save because of the latest movement
	moves       []move    // not yet written down with a clip
	// The newest finished piece of video, for a picture of what it sees.
	latest struct {
		head []byte
		chunk
	}
	// The last movement in each part of the picture.
	spots [store.MaskColumns * store.MaskRows]time.Time

	// Only used by the goroutine that receives the video.
	waiting []chunk // the last seconds, in case something moves
	clip    *openClip
}

type openClip struct {
	file       *os.File
	start, end time.Time
	length     time.Duration
	always     bool
}

type move struct{ from, to time.Time }

func (w *worker) set(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (w *worker) status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := Status{State: "ready", Level: w.level, Moving: w.recording && time.Now().Before(w.until)}
	recent := time.Now().Add(-1500 * time.Millisecond) // longer than people wait for the next look
	s.Spots = store.NewMask(func(i int) bool { return w.spots[i].After(recent) })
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

func source(c store.Camera, sub bool) []string {
	return []string{"-rtsp_transport", "tcp", "-timeout", "15000000", "-i", "rtsp://" + media.RTSPAddr + "/" + media.StreamName(c.ID, sub)}
}

// original passes on the camera's own video, only packed differently.
func original(c store.Camera) []string {
	args := append(source(c, false), "-map", "0:v:0", "-c:v", "copy", "-bsf:v", "dump_extra=freq=keyframe")
	switch c.Info.Audio {
	case "":
	case "aac":
		args = append(args, "-map", "0:a:0?", "-c:a", "copy")
	default:
		args = append(args, "-map", "0:a:0?", "-c:a", "aac", "-b:a", "48k")
	}
	return append(args, "-max_interleave_delta", "1000000", "-flush_packets", "1", "-muxdelay", "0", "-muxpreload", "0", "-f", "mpegts", "pipe:1")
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
	args := append([]string{"-threads", "1"}, source(w.camera, sub)...)
	args = append(args, "-map", "0:v:0", "-vf", "scale="+strconv.Itoa(frameWidth)+":"+strconv.Itoa(height)+":flags=area,format=gray",
		"-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1")
	defer w.set(func() { w.watching, w.level = false, 0 })
	return pipe(ctx, args, func(in io.Reader) error {
		d := newDetector(frameWidth, height)
		picture := make([]byte, frameWidth*height)
		var last time.Time
		var mask *store.Mask
		for {
			if _, err := io.ReadFull(in, picture); err != nil {
				return err
			}
			now := time.Now()
			if now.Sub(last) < framePace {
				continue
			}
			last = now
			if m := w.mask.Load(); m != mask {
				mask = m
				d.mask(*m)
			}
			level, moving := d.frame(picture, int(w.sensitivity.Load()))
			w.set(func() {
				w.watching = true
				w.level = max(level, w.level*0.8) // falls slowly, so that people can see it
				for i, on := range d.where {
					if on {
						w.spots[i] = now
					}
				}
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
	if n := len(w.moves); n > 0 && now.Sub(w.moves[n-1].to) <= time.Duration(s.After)*time.Second {
		w.moves[n-1].to = now
		return
	}
	w.moves = append(w.moves[max(0, len(w.moves)-1000):], move{now.Add(-reaction), now})
}

// movesIn takes out the movement during a clip, in milliseconds from its start.
func (w *worker) movesIn(c *openClip) [][2]int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out [][2]int64
	length := c.end.Sub(c.start).Milliseconds()
	for _, m := range w.moves {
		from, to := max(m.from.Sub(c.start).Milliseconds(), 0), min(m.to.Sub(c.start).Milliseconds(), length)
		if from < to {
			out = append(out, [2]int64{from, to})
		}
	}
	w.moves = slices.DeleteFunc(w.moves, func(m move) bool { return !m.to.After(c.end) })
	return out
}

/* video */

func (w *worker) receive(ctx context.Context) error {
	defer func() {
		w.closeClip()
		w.waiting = nil
		w.set(func() { w.arriving = false })
	}()
	return pipe(ctx, original(w.camera), func(in io.Reader) error {
		return split(in, time.Now, w.add)
	})
}

// add saves the next piece of video if something is moving or the camera always
// records, or else keeps it in memory for a few seconds.
func (w *worker) add(head []byte, c chunk) {
	always := w.always.Load()
	var from, until time.Time
	w.set(func() {
		w.arriving, from, until = true, w.from, w.until
		w.latest.head, w.latest.chunk = head, c
	})
	if w.clip != nil {
		if w.clip.always != always || !always && c.at.After(until) {
			w.closeClip()
		} else {
			if w.clip.length+c.length > time.Duration(w.r.settings().Minutes)*time.Minute {
				w.closeClip()
				w.openClip(head, c.at, always)
			}
			if w.clip != nil {
				w.write(c)
				return
			}
		}
	}
	w.waiting = append(w.waiting, c)
	if always || !c.end.Before(from) && !c.at.After(until) {
		if !always {
			w.forget(from)
		}
		w.openClip(head, w.waiting[0].at, always)
		if w.clip != nil {
			for _, x := range w.waiting {
				w.write(x)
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

func (w *worker) openClip(head []byte, start time.Time, always bool) {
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
	w.clip = &openClip{file: f, start: start, end: start, always: always}
	w.note(nil) // a power cut must not turn it into a clip full of movement
	w.set(func() { w.recording, w.problem = true, "" })
}

// note keeps what is known about the open clip next to it.
func (w *worker) note(moves [][2]int64) {
	if err := writeNote(w.clip.file.Name(), note{w.clip.start.UnixMilli(), w.clip.always, moves}); err != nil {
		w.failed(err)
	}
}

func (w *worker) write(c chunk) {
	if w.clip == nil {
		return
	}
	w.clip.end = c.end
	w.clip.length += c.length
	if _, err := w.clip.file.Write(c.data); err != nil {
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
	// The first pictures after connecting arrive in a burst, which makes the start
	// look later than it was. By now the clock has settled.
	if start := c.end.Add(-c.length); start.Before(c.start) {
		c.start = start
	}
	w.note(w.movesIn(c))
	w.clip = nil
	w.set(func() { w.recording = false })
	if err := c.file.Close(); err != nil {
		w.failed(err)
	}
	w.r.running.Go(func() { w.r.finish(c.file.Name()) })
}
