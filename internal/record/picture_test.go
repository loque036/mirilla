package record

import (
	"bytes"
	"image/jpeg"
	"os/exec"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/store"
)

func TestPicture(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=1920x1080:rate=10:duration=4",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "10", "-pix_fmt", "yuv420p", "-muxdelay", "0", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	c := store.Camera{ID: "cam_a1"}
	w := &worker{camera: c}
	split(bytes.NewReader(out), time.Now, func(head []byte, x chunk) { w.latest.head, w.latest.chunk = head, x })
	w.arriving, w.latest.end = true, time.Now()
	r := &Recorder{workers: map[string]*worker{c.ID: w}}
	b, err := r.Picture(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	p, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil || p.Width != 1280 || p.Height != 720 {
		t.Error(p, err)
	}
	// Asking again at once gives the same one, even when the camera is gone.
	w.latest.end = time.Time{}
	if again, err := r.Picture(t.Context(), c); err != nil || !bytes.Equal(again, b) {
		t.Error("made again", err)
	}
}
