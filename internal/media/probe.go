package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/loque036/mirilla/internal/store"
)

// Reasons a test can fail, as codes the interface translates.
var (
	ErrLogin       = errors.New("login")
	ErrUnreachable = errors.New("unreachable")
	ErrPath        = errors.New("path")
	ErrNoVideo     = errors.New("no_video")
	ErrFailed      = errors.New("failed")
)

// Probe connects to a stream for a few seconds and reports what it contains.
func Probe(ctx context.Context, address, user, pass string) (store.Info, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-rtsp_transport", "tcp", "-timeout", "8000000",
		"-read_intervals", "%+4",
		"-show_entries", "stream=index,codec_type,codec_name,width,height:packet=stream_index",
		"-of", "json", withLogin(address, user, pass))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return store.Info{}, ErrUnreachable
		}
		return store.Info{}, reason(errOut.String())
	}
	return parseProbe(out.Bytes())
}

func reason(stderr string) error {
	s := strings.ToLower(stderr)
	for _, r := range []struct {
		text string
		err  error
	}{
		{"401", ErrLogin}, {"403", ErrLogin}, {"404", ErrPath}, {"400", ErrPath}, {"454", ErrPath},
		{"refused", ErrUnreachable}, {"timed out", ErrUnreachable}, {"no route", ErrUnreachable},
		{"unreachable", ErrUnreachable}, {"resolve", ErrUnreachable},
	} {
		if strings.Contains(s, r.text) {
			return r.err
		}
	}
	return ErrFailed
}

func parseProbe(b []byte) (store.Info, error) {
	var p struct {
		Packets []struct {
			Stream int `json:"stream_index"`
		} `json:"packets"`
		Streams []struct {
			Index  int    `json:"index"`
			Type   string `json:"codec_type"`
			Codec  string `json:"codec_name"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return store.Info{}, ErrFailed
	}
	packets := map[int]int{}
	for _, k := range p.Packets {
		packets[k.Stream]++
	}
	var i store.Info
	for _, s := range p.Streams {
		switch {
		case s.Type == "video" && i.Video == "" && packets[s.Index] > 0:
			i.Video, i.Width, i.Height = s.Codec, s.Width, s.Height
		case s.Type == "audio" && i.Audio == "" && packets[s.Index] > 0:
			i.Audio = s.Codec
		case s.Type == "audio" && packets[s.Index] == 0:
			i.Silent = true
		}
	}
	if i.Audio != "" {
		i.Silent = false
	}
	if i.Video == "" {
		return i, ErrNoVideo
	}
	return i, nil
}
