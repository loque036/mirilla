package record

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/store"
)

const testHeight = 90

// scene is a grey garden with camera noise.
func scene(brightness int) []byte {
	f := make([]byte, frameWidth*testHeight)
	for i := range f {
		f[i] = byte(brightness + (i%frameWidth)/4 + rand.IntN(7) - 3)
	}
	return f
}

func box(f []byte, x, y, w, h, v int) []byte {
	for j := y; j < y+h; j++ {
		for i := max(x, 0); i < min(x+w, frameWidth); i++ {
			f[j*frameWidth+i] = byte(v)
		}
	}
	return f
}

// count returns in how many of n frames something moved.
func count(d *detector, n int, picture func(i int) []byte) int {
	found := 0
	for i := range n {
		if _, moving := d.frame(picture(i), store.DefaultSensitivity); moving {
			found++
		}
	}
	return found
}

func TestDetector(t *testing.T) {
	quiet := func(int) []byte { return scene(90) }
	fresh := func() *detector {
		d := newDetector(frameWidth, testHeight)
		if n := count(d, 100, quiet); n > 0 {
			t.Fatalf("a still picture moved in %d frames", n)
		}
		return d
	}
	if n := count(fresh(), 30, func(i int) []byte { return box(scene(90), i*4, 40, 8, 22, 30) }); n < 15 {
		t.Errorf("somebody walking was seen in only %d of 30 frames", n)
	}
	if n := count(fresh(), 60, func(i int) []byte { return scene(90 + i) }); n > 0 {
		t.Errorf("a slowly brighter picture moved in %d frames", n)
	}
	if n := count(fresh(), 60, func(i int) []byte { return scene(200) }); n > 0 {
		t.Errorf("switching the light on moved in %d frames", n)
	}
	d := fresh()
	parked := func(i int) []byte { return box(scene(90), min(i*3, 60), 40, 40, 20, 200) }
	if n := count(d, 25, parked); n < 10 {
		t.Errorf("a car arriving was seen in only %d frames", n)
	}
	if n := count(d, 100, func(int) []byte { return parked(99) }); n > 8 {
		t.Errorf("a parked car still moved in %d frames", n)
	}
	if n := count(d, 100, quiet); n == 0 || n > 8 {
		t.Errorf("a car that vanished moved in %d frames", n)
	}
	digits := func(i int) []byte { return box(scene(90), 5+2*(i/5%4), 3, 3, 3, 240) }
	if n := count(fresh(), 200, digits); n > 0 {
		t.Errorf("a clock in the picture moved in %d frames", n)
	}
	if a, _ := limits(10); a > 0.0006 {
		t.Errorf("highest sensitivity needs %v", a)
	}
}

func TestClockFollowsTheCamera(t *testing.T) {
	now := time.Now()
	var c ptsClock
	for i := range 100 {
		pts := time.Duration(i) * time.Second
		at, err := c.time(pts, now.Add(pts+time.Duration(rand.IntN(400))*time.Millisecond))
		if off := at.Sub(now.Add(pts)); err != nil || off < 0 || off > 500*time.Millisecond {
			t.Fatalf("second %d: off by %v, %v", i, off, err)
		}
	}
	if _, err := c.time(500*time.Hour, now); err != errClock {
		t.Error("a jump forward was not noticed")
	}
	// The time stamps start again after 26 and a half hours.
	c = ptsClock{}
	c.time(ptsRound-time.Second, now)
	if at, err := c.time(time.Second, now.Add(2*time.Second)); err != nil || at.Sub(now) < time.Second || at.Sub(now) > 3*time.Second {
		t.Errorf("starting again: %v %v", at.Sub(now), err)
	}
}

func openTestLibrary(t *testing.T) *Library {
	t.Helper()
	l, err := OpenLibrary(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func fakeClip(t *testing.T, l *Library, at time.Time) Clip {
	t.Helper()
	start := at.UnixMilli()
	if err := l.Add(Clip{Camera: "cam_a1", Start: start, Length: 20_000}, "Terraza 1", time.UTC, make([]byte, 100), []byte("jpg")); err != nil {
		t.Fatal(err)
	}
	for _, c := range l.clips["cam_a1"] {
		if c.Start == start {
			return c
		}
	}
	t.Fatal("not in the library")
	return Clip{}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"Terraza 1": "terraza_1", " Jardín / Ñu ": "jardín_ñu", "Градина 2": "градина_2", "../..": "camera", "": "camera", "a.b\\c:d": "a_b_c_d"} {
		if got := fileName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	server := time.Local
	defer func() { time.Local = server }()
	time.Local, _ = time.LoadLocation("Europe/Madrid")
	sofia, _ := time.LoadLocation("Europe/Sofia")
	l := openTestLibrary(t)
	add := func(id string, at time.Time) {
		if err := l.Add(Clip{Camera: id, Start: at.UnixMilli(), Length: 1000}, "Garage", sofia, []byte("x"), nil); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 23, 23, 35, 6, 0, time.Local)
	add("cam_a1", at)
	add("cam_b2", at) // another camera with the same name
	for id, want := range map[string]string{"cam_a1": "garage/2026-12-23/garage-20261224_003506.mp4", "cam_b2": "garage/2026-12-23/garage-20261224_003506_2.mp4"} {
		if got := l.clips[id][0].File; got != want {
			t.Errorf("%s: %s", id, got)
		}
	}
}

func TestLibrary(t *testing.T) {
	l := openTestLibrary(t)
	now := time.Now().Truncate(time.Millisecond)
	old := fakeClip(t, l, now.AddDate(0, 0, -15))
	recent := fakeClip(t, l, now.Add(-time.Hour))
	gone := fakeClip(t, l, now.Add(-2*time.Hour))
	os.Remove(l.path(gone))
	l = &Library{dir: l.dir, slots: l.slots, clips: map[string][]Clip{}} // a new start
	os.WriteFile(filepath.Join(l.dir, "terraza_1", "notes.txt"), []byte("mine"), 0o600)

	l.tidy(now.AddDate(0, 0, -14))
	if _, err := os.Stat(l.path(old)); err != nil {
		t.Error("removed something before knowing what is there")
	}
	if err := l.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := l.Clips("cam_a1", time.Time{}, now)
	if len(all) != 2 || !reflect.DeepEqual(all, []Clip{old, recent}) || l.used != 200 {
		t.Fatalf("found %+v, %d bytes", all, l.used)
	}
	if got := l.Clips("cam_a1", now.Add(-time.Hour+10*time.Second), now); len(got) != 1 {
		t.Errorf("a clip that began before the period: %v", got)
	}
	l.tidy(now.AddDate(0, 0, -14))
	if _, err := os.Stat(filepath.Dir(l.path(old))); !os.IsNotExist(err) {
		t.Error("the old day is still there")
	}
	if _, _, ok := l.Files("cam_a1", recent.Start); !ok || l.used != 100 {
		t.Error("the recent clip is gone")
	}
	if _, err := os.Stat(filepath.Join(l.dir, "terraza_1", "notes.txt")); err != nil {
		t.Error("removed a file that isn't a recording")
	}

	// A nearly full disk: only as much as needed goes, oldest first.
	fakeClip(t, l, now.Add(-30*time.Minute))
	c := fakeClip(t, l, now.Add(-10*time.Minute))
	if n := l.remove(func(Clip) bool { return true }, 150); n != 2 {
		t.Errorf("removed %d", n)
	}
	if left := l.Clips("cam_a1", time.Time{}, now); len(left) != 1 || !reflect.DeepEqual(left[0], c) {
		t.Errorf("left: %v", left)
	}
	if reserve(100<<30) != 5<<30 || reserve(5<<40) != 20<<30 || reserve(4<<30) != 1<<30 {
		t.Error("wrong reserve")
	}
}

// TestClips feeds chunks to a worker and looks at which ones it saves.
func TestClips(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := openTestLibrary(t)
	w := &worker{r: New(l, st), camera: store.Camera{ID: "cam_a1"}}
	zero := time.Now()
	at := func(s int) time.Time { return zero.Add(time.Duration(s) * time.Second) }
	feed := func(from, to int) {
		for s := from; s < to; s++ {
			w.add([]byte{'H'}, chunk{data: []byte{byte(s)}, at: at(s), end: at(s + 1), length: time.Second})
		}
	}
	saved := func() map[int]string {
		w.r.running.Wait()
		out := map[int]string{}
		for _, f := range l.leftovers() {
			b, _ := os.ReadFile(f)
			for s := range 1000 {
				if f == l.unfinished("cam_a1", at(s)) {
					out[s] = string(b)
				}
			}
			os.Remove(f)
		}
		return out
	}
	run := func(from, to int) string {
		b := []byte{'H'}
		for s := from; s < to; s++ {
			b = append(b, byte(s))
		}
		return string(b)
	}

	feed(0, 30)
	if len(saved()) != 0 || len(w.waiting) > 8 {
		t.Fatalf("still picture: %d chunks waiting", len(w.waiting))
	}
	w.moved(at(30)) // saves 5 + 1 seconds before and 10 after
	feed(30, 36)
	w.moved(at(36)) // still moving
	if s := w.status(); s.State != "recording" {
		t.Error("state", s)
	}
	feed(36, 60)
	got := saved()
	if want := run(23, 47); len(got) != 1 || got[23] != want {
		t.Errorf("got %v, want %q", got, want)
	}
	w.moved(at(60))
	feed(60, 62)
	w.closeClip() // the camera drops out
	if got := saved(); len(got) != 1 || got[53] != run(53, 62) {
		t.Errorf("dropped out: %v", got)
	}

	// Always: everything is saved, no file is longer than allowed, and the
	// movement is written down next to it.
	w.waiting = nil
	w.always.Store(true)
	if err := st.SetRecording(store.Recording{Days: 14, Before: 5, After: 10, Minutes: 1}); err != nil {
		t.Fatal(err)
	}
	w.set(func() { w.moves = nil })
	feed(100, 130)
	w.moved(at(130))
	w.moved(at(134))
	w.moved(at(150))
	feed(130, 158)
	w.moved(at(158))
	w.moved(at(162))
	feed(158, 170)
	w.always.Store(false) // back to movement only: that file ends
	w.set(func() { w.until = at(165) })
	feed(170, 190)
	late := &openClip{start: at(203), end: at(210), length: 10 * time.Second}
	if f, err := os.Create(l.unfinished("cam_a1", late.start)); err == nil {
		late.file, w.clip = f, late // three seconds of it came in a burst
		w.closeClip()
		os.Remove(f.Name())
		if !late.start.Equal(at(200)) {
			t.Error("the start was not corrected", late.start.Sub(zero))
		}
	}
	notes := map[int]note{}
	for _, s := range []int{100, 160} {
		b, _ := os.ReadFile(notePath(l.unfinished("cam_a1", at(s))))
		var n note
		json.Unmarshal(b, &n)
		if n.Start != at(s).UnixMilli() {
			t.Error("start", s, n.Start)
		}
		n.Start = 0
		notes[s] = n
	}
	if got := saved(); len(got) != 2 || got[100] != run(100, 160) || got[160] != run(160, 170) {
		t.Errorf("always: %v", got)
	}
	want := map[int]note{100: {0, true, [][2]int64{{29000, 34000}, {49000, 60000}}}, 160: {0, true, [][2]int64{{0, 2000}}}}
	if !reflect.DeepEqual(notes, want) {
		t.Errorf("movement: %+v", notes)
	}

	l.full = true
	w.waiting = nil
	w.moved(at(280))
	feed(280, 282)
	if s := w.status(); len(saved()) != 0 || s.State != "disk" {
		t.Error("recorded on a full disk", s)
	}
}

// TestRealVideo runs FFmpeg, where there is one, from stream to finished clip.
func TestRealVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=10:duration=8", "-f", "lavfi", "-i", "sine=duration=8",
		"-c:v", "libx264", "-g", "20", "-bf", "0", "-pix_fmt", "yuv420p", "-c:a", "aac", "-muxdelay", "0", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	l := openTestLibrary(t)
	start := time.Now().Truncate(time.Millisecond)
	file := l.unfinished("cam_a1", start)
	n := 0
	split(bytes.NewReader(out), time.Now, func(head []byte, c chunk) {
		if n++; n == 2 { // starting at the second key frame, as a real clip does
			os.WriteFile(file, head, 0o600)
		}
		if n >= 2 {
			f, _ := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o600)
			f.Write(c.data)
			f.Close()
		}
	})
	if n != 4 {
		t.Fatalf("%d chunks, want 4", n)
	}
	writeNote(file, note{start.UnixMilli(), true, [][2]int64{{2000, 3000}, {4000, 9000}, {9500, 9900}}})
	if err := l.finish(context.Background(), file, "Door", time.UTC, "small"); err != nil {
		t.Fatal(err)
	}
	clips := l.Clips("cam_a1", start.Add(-time.Second), start.Add(time.Second))
	if len(clips) != 1 || clips[0].Start != start.UnixMilli() || clips[0].Length < 5700 || clips[0].Length > 6300 {
		t.Fatalf("%+v", clips)
	}
	video, picture, _ := l.Files("cam_a1", clips[0].Start)
	if v, err := inspect(context.Background(), video); err != nil || v.codec != "h264" || v.length < 5700*time.Millisecond {
		t.Errorf("%+v %v", v, err)
	}
	if b, err := l.Preview(context.Background(), "cam_a1", clips[0].Start, time.Hour); err != nil || len(b) < 1000 || b[0] != 0xff {
		t.Error("no preview", len(b), err)
	}
	if left, _ := os.ReadDir(filepath.Join(l.dir, "unfinished")); len(left) != 0 {
		t.Error("left behind", left)
	}
	if s, err := os.Stat(picture); err != nil || s.Size() < 1000 {
		t.Error("no picture", err)
	}
	if len(l.leftovers()) != 0 {
		t.Error("the stream was not cleaned up")
	}
	// The picture has a folder of its own; one from before that moves there.
	beside := picturePath(video)
	if _, err := os.Stat(beside); err == nil || !strings.HasPrefix(picture, filepath.Join(l.dir, pictures)) {
		t.Error("the picture is next to the video", picture)
	}
	os.Rename(picture, beside)
	// Without the list, the videos know what they are.
	os.Remove(filepath.Join(l.dir, listName))
	again := &Library{dir: l.dir, slots: l.slots, clips: map[string][]Clip{}}
	if err := again.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := again.Clips("cam_a1", start.Add(-time.Second), start.Add(time.Second)); len(got) != 1 || got[0].Start != clips[0].Start || got[0].File != clips[0].File || got[0].Size != clips[0].Size || !got[0].Always || !reflect.DeepEqual(got[0].Moves, clips[0].Moves) || len(got[0].Moves) != 2 || got[0].Moves[1] != [2]int64{4000, got[0].Length} {
		t.Errorf("found again: %+v, was %+v", got, clips)
	}
	if _, err := os.Stat(picture); err != nil {
		t.Error("the picture did not move", err)
	}
	if _, err := os.Stat(beside); err == nil {
		t.Error("the picture is still next to the video")
	}
}

func TestMask(t *testing.T) {
	left := store.NewMask(func(i int) bool { return i%store.MaskColumns < store.MaskColumns/2 })
	// Somebody walks up and down in one half of the picture.
	seen := func(x int) (int, *detector) {
		d := newDetector(frameWidth, testHeight)
		d.mask(left)
		count(d, 60, func(int) []byte { return scene(90) })
		return count(d, 30, func(i int) []byte { return box(scene(90), x, i*2, 16, 14, 30) }), d
	}
	if n, d := seen(30); n > 0 {
		t.Errorf("movement under the mask counted in %d frames", n)
	} else if !slices.Contains(d.where[:], true) {
		t.Error("movement under the mask is not shown")
	}
	if n, _ := seen(110); n < 15 {
		t.Errorf("movement next to the mask was seen in only %d of 30 frames", n)
	}
}

// TestSqueeze makes a recording smaller where there is a graphics chip, and
// checks that nothing is lost where the chip fails.
func TestSqueeze(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	stream, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=10:duration=6", "-f", "lavfi", "-i", "sine=duration=6",
		"-vf", "noise=alls=20:allf=t", "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "8M", "-g", "20", "-pix_fmt", "yuv420p", "-c:a", "aac", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	try := func(device, codec string) int64 {
		l := openTestLibrary(t)
		l.device.Store(&device)
		start := time.Now().Truncate(time.Millisecond)
		file := l.unfinished("cam_a1", start)
		if err := os.WriteFile(file, stream, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := l.finish(context.Background(), file, "Door", time.UTC, "small"); err != nil {
			t.Fatal(err)
		}
		path, picture, ok := l.Files("cam_a1", start.UnixMilli())
		v, err := inspect(context.Background(), path)
		if !ok || err != nil || v.codec != codec || v.width != 1280 || v.length < 5*time.Second || !exists(picture) {
			t.Fatalf("%q: %+v %v, picture %v", device, v, err, exists(picture))
		}
		if c, ok := parseComment(v.comment); !ok || c.Start != start.UnixMilli() {
			t.Error("the video doesn't know what it is:", v.comment)
		}
		if s, _ := exec.Command("ffprobe", "-v", "error", "-select_streams", "a", "-show_entries", "stream=codec_name", "-of", "csv=p=0", path).Output(); strings.TrimSpace(string(s)) != "aac" {
			t.Errorf("sound: %q", s)
		}
		return l.used
	}
	full := try("/dev/null", "h264")
	device := findEncoder(context.Background())
	if device == "" {
		t.Skip("no graphics chip")
	}
	if small := try(device, "hevc"); small > full/2 {
		t.Errorf("%d bytes, was %d", small, full)
	} else {
		t.Logf("%d bytes, was %d", small, full)
	}
}
