package record

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/loque036/mirilla/internal/media"
	"github.com/loque036/mirilla/internal/store"
)

const (
	pictureAge  = 3 * time.Second  // how long a picture is given out again
	pictureTime = 9 * time.Second  // Home Assistant waits ten
	chunkAge    = 20 * time.Second // older video is no longer what the camera sees
)

// album has still pictures, made only when somebody asks.
type album struct {
	mu  sync.Mutex
	all map[string]*picture
}

type picture struct {
	making chan struct{} // holds one while the picture is being made
	at     time.Time
	jpeg   []byte
}

// making limits how many are made at the same time, so that a page full of
// cameras doesn't slow down recording.
var making = make(chan struct{}, 3)

// Picture is what a camera sees now, as JPEG.
func (r *Recorder) Picture(ctx context.Context, c store.Camera) ([]byte, error) {
	ctx, stop := context.WithTimeout(ctx, pictureTime)
	defer stop()
	r.album.mu.Lock()
	if r.album.all == nil {
		r.album.all = map[string]*picture{}
	}
	p := r.album.all[c.ID]
	if p == nil {
		p = &picture{making: make(chan struct{}, 1)}
		r.album.all[c.ID] = p
	}
	r.album.mu.Unlock()

	select {
	case p.making <- struct{}{}:
		defer func() { <-p.making }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if time.Since(p.at) < pictureAge {
		return p.jpeg, nil
	}
	select {
	case making <- struct{}{}:
		defer func() { <-making }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	jpeg, err := r.look(ctx, c)
	if err != nil {
		return nil, err
	}
	p.at, p.jpeg = time.Now(), jpeg
	return jpeg, nil
}

func (r *Recorder) look(ctx context.Context, c store.Camera) ([]byte, error) {
	r.mu.Lock()
	w := r.workers[c.ID]
	r.mu.Unlock()
	if w != nil { // its video is already here
		var ts []byte
		w.set(func() {
			if w.arriving && time.Since(w.latest.end) < chunkAge {
				ts = append(append(ts, w.latest.head...), w.latest.data...)
			}
		})
		if ts != nil {
			if b, err := still(ctx, []string{"-f", "mpegts", "-i", "pipe:0"}, bytes.NewReader(ts)); err == nil {
				return b, nil
			}
		}
	}
	return still(ctx, source(c, c.Sub != ""), nil)
}

func still(ctx context.Context, from []string, in io.Reader) ([]byte, error) {
	args := append([]string{"-hide_banner", "-loglevel", "error", "-threads", "1"}, from...)
	args = append(args, "-map", "0:v:0", "-frames:v", "1", "-vf", "scale='min(1280,iw)':-2", "-q:v", "4", "-f", "mjpeg", "pipe:1")
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.WaitDelay = time.Second
	cmd.Stdin = in
	var problem tail
	cmd.Stderr = &problem
	b, err := cmd.Output()
	if len(b) > 0 {
		return b, nil
	}
	if s := strings.TrimSpace(problem.String()); s != "" {
		return nil, errors.New(media.Redact(s))
	}
	if err == nil {
		err = errors.New("no picture")
	}
	return nil, err
}

// Live passes on a camera's video as a transport stream until ctx ends.
func Live(ctx context.Context, c store.Camera, to io.Writer) error {
	return pipe(ctx, original(c), func(in io.Reader) error {
		_, err := io.Copy(to, in)
		return err
	})
}
