package media

import (
	"strings"
	"testing"

	"github.com/loque036/mirilla/internal/store"
)

func TestParseAddress(t *testing.T) {
	clean, user, pass, err := ParseAddress(" rtsp://me:p%40ss@10.0.0.5:8554/stream1?x=1#exec ")
	if err != nil || clean != "rtsp://10.0.0.5:8554/stream1?x=1" || user != "me" || pass != "p@ss" {
		t.Fatalf("got %q %q %q %v", clean, user, pass, err)
	}
	for _, bad := range []string{
		"", "10.0.0.5", "http://10.0.0.5/", "exec:rm -rf /", "ffmpeg:rtsp://10.0.0.5/", "rtsp:///x",
		"file:///etc/passwd", "rtsp://10.0.0.5/${HOME}", "echo:hello",
	} {
		if _, _, _, err := ParseAddress(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestSource(t *testing.T) {
	c := store.Camera{Main: "rtsp://10.0.0.5/a", Sub: "rtsp://10.0.0.5/b", User: "me", Pass: "p@#/${X}", Info: store.Info{Silent: true}}
	s := Source(c, false)
	if !strings.HasSuffix(s, "@10.0.0.5/a#backchannel=0#media=video") || strings.Contains(s, "$") || strings.Count(s, "#") != 2 {
		t.Errorf("main: %s", s)
	}
	if s := Source(c, true); !strings.HasSuffix(s, "/b#backchannel=0") {
		t.Errorf("sub: %s", s)
	}
}

func TestHost(t *testing.T) {
	for in, want := range map[string]string{"rtsp://a/x": "a:554", "rtsps://a/x": "a:322", "rtsp://[::1]:99/x": "[::1]:99"} {
		if got := Host(in); got != want {
			t.Errorf("%s: got %s", in, got)
		}
	}
}

func TestParseProbe(t *testing.T) {
	const streams = `"streams":[{"index":0,"codec_type":"audio","codec_name":"pcm_mulaw"},{"index":1,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`
	i, err := parseProbe([]byte(`{"packets":[{"stream_index":1},{"stream_index":1}],` + streams))
	if err != nil || !i.Silent || i.Audio != "" || i.Width != 1920 || i.Video != "h264" {
		t.Errorf("silent camera: %+v %v", i, err)
	}
	i, err = parseProbe([]byte(`{"packets":[{"stream_index":1},{"stream_index":0}],` + streams))
	if err != nil || i.Silent || i.Audio != "pcm_mulaw" {
		t.Errorf("camera with sound: %+v %v", i, err)
	}
	if _, err = parseProbe([]byte(`{"packets":[],` + streams)); err != ErrNoVideo {
		t.Errorf("no video: %v", err)
	}
}

func TestReasonAndRedact(t *testing.T) {
	if reason("method DESCRIBE failed: 401 Unauthorized") != ErrLogin || reason("Connection refused") != ErrUnreachable {
		t.Error("wrong reason")
	}
	if got := Redact("dial rtsp://me:se@cret@10.0.0.5/x"); got != "dial rtsp://***@10.0.0.5/x" {
		t.Error(got)
	}
}
