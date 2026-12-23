package record

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPieces(t *testing.T) {
	a, b, c := Clip{Start: 0, Length: 60_100}, Clip{Start: 60_000, Length: 60_000}, Clip{Start: 130_000, Length: 10_000}
	all := []Clip{a, b, c}
	for _, x := range []struct {
		from, to int64
		want     []Clip
	}{
		{0, 60_100, []Clip{a}}, // the whole first file, not the overlap
		{50_000, 70_000, []Clip{a, b}},
		{60_050, 70_000, []Clip{b}},
		{100_000, 135_000, []Clip{b}}, // ends where the recording does
		{125_000, 135_000, []Clip{c}},
		{121_000, 129_000, nil},
	} {
		if got := pieces(all, x.from, x.to); !reflect.DeepEqual(got, x.want) {
			t.Errorf("%d-%d: %v", x.from, x.to, got)
		}
	}
}

func TestClockText(t *testing.T) {
	sofia, _ := time.LoadLocation("Europe/Sofia")
	text, filter := clockFilter(time.UnixMilli(1_798_000_000_250).In(sofia), "right", "x.txt")
	if text != `%{pts:gmtime:1798007200:%d/%m/%Y %H\:%M\:%S}` || !strings.Contains(filter, "PTS+0.250/TB") || !strings.Contains(filter, "x=w-tw") {
		t.Error(text, filter)
	}
}

// TestExport cuts across two files, with and without the clock.
func TestExport(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	l := openTestLibrary(t)
	l.loaded = true
	start := int64(1_798_000_000_000)
	for i := range int64(2) {
		file := filepath.Join(t.TempDir(), "x.mp4")
		if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("color=gray:size=640x360:rate=10:duration=%d", 6), "-f", "lavfi", "-i", "sine=duration=6",
			"-c:v", "libx264", "-g", "10", "-pix_fmt", "yuv420p", "-c:a", "aac", file).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		b, _ := os.ReadFile(file)
		if err := l.Add(Clip{Camera: "cam_a1", Start: start + i*6500, Length: 6000, Always: true}, "Door", time.UTC, b, nil); err != nil {
			t.Fatal(err)
		}
	}
	r := Request{Owner: "ana", Camera: "cam_a1", Name: "Front Door", Zone: time.UTC, From: start + 4000, To: start + 9500, Clock: "off"}
	run := func() string {
		id, err := l.StartExport(r)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := l.Export("bob", id); err == nil {
			t.Error("somebody else sees it")
		}
		for range 300 {
			done, name, file, err := l.Export("ana", id)
			if err != nil {
				t.Fatal(err)
			}
			if file != "" {
				if done != 1 || name != "front_door-20261223_042644.mp4" {
					t.Error(done, name)
				}
				return file
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("never ready")
		return ""
	}
	length := func(file string) time.Duration {
		v, err := inspect(context.Background(), file)
		if err != nil {
			t.Fatal(err)
		}
		return v.length
	}
	if d := length(run()); d < 5*time.Second || d > 7*time.Second {
		t.Error("without the clock:", d)
	}
	if _, err := os.Stat(Font); err != nil {
		fonts, _ := filepath.Glob("/usr/share/fonts/truetype/*/*.ttf")
		if len(fonts) == 0 {
			t.Skip("no font")
		}
		Font = fonts[0]
	}
	r.Clock = "left"
	file := run()
	if d := length(file); d < 5300*time.Millisecond || d > 5800*time.Millisecond {
		t.Error("with the clock:", d)
	}
	// The corner with the clock is dark now, the opposite one still grey.
	shade := func(x string) byte {
		b, err := exec.Command("ffmpeg", "-v", "error", "-ss", "2", "-i", file, "-frames:v", "1", "-vf", "crop=8:8:"+x+",scale=1:1,format=gray", "-f", "rawvideo", "pipe:1").Output()
		if err != nil || len(b) != 1 {
			t.Fatal(err, len(b))
		}
		return b[0]
	}
	if clock, plain := shade("4:4"), shade("600:300"); clock > 70 || plain < 100 {
		t.Error("clock", clock, "plain", plain)
	}
	l.tidyExports(true)
	if left, _ := os.ReadDir(filepath.Join(l.dir, "unfinished")); len(left) != 0 {
		t.Error("left behind", left)
	}
	r.From, r.To = start+100_000, start+200_000
	if _, err := l.StartExport(r); err != ErrNothing {
		t.Error(err)
	}
}
