package media

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/loque036/mirilla/internal/store"
)

// APIAddr is where go2rtc listens. Only this machine can reach it.
const APIAddr = "127.0.0.1:1984"

// RTSPAddr is where the recorder gets the streams from go2rtc, so that a camera
// is only asked once however many are watching.
const RTSPAddr = "127.0.0.1:8554"

type Go2rtc struct {
	bin, config string
	cameras     func() []store.Camera
	client      http.Client
}

func NewGo2rtc(bin, dataDir string, cameras func() []store.Camera) *Go2rtc {
	return &Go2rtc{
		bin: bin, config: filepath.Join(dataDir, "go2rtc.yaml"), cameras: cameras,
		client: http.Client{Timeout: 5 * time.Second},
	}
}

func StreamName(id string, sub bool) string {
	if sub {
		return id + "_sub"
	}
	return id
}

func streams(c store.Camera) map[string]string {
	m := map[string]string{StreamName(c.ID, false): Source(c, false)}
	if c.Sub != "" {
		m[StreamName(c.ID, true)] = Source(c, true)
	}
	return m
}

// config is written as plain YAML because go2rtc edits this file itself when a
// camera is added. Leaving out its exec, echo and expr modules means a camera
// address can never start a program.
func config(cameras []store.Camera) string {
	var b strings.Builder
	b.WriteString("# Written by Mirilla at every start. Changes made here are lost.\n")
	b.WriteString("app:\n  modules: [api, ws, rtsp, mp4]\n")
	b.WriteString("api:\n  listen: \"" + APIAddr + "\"\n  origin: \"*\"\n")
	b.WriteString("rtsp:\n  listen: \"" + RTSPAddr + "\"\n")
	b.WriteString("log:\n  level: warn\n  format: text\n")
	if len(cameras) > 0 {
		b.WriteString("streams:\n")
	}
	for _, c := range cameras {
		m := streams(c)
		for _, name := range slices.Sorted(maps.Keys(m)) {
			src, _ := json.Marshal(m[name]) // a JSON text is also a YAML text
			fmt.Fprintf(&b, "  %s:\n    - %s\n", name, src)
		}
	}
	return b.String()
}

// Run keeps go2rtc alive until ctx ends.
func (g *Go2rtc) Run(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := g.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		slog.Error("go2rtc stopped, starting it again", "err", err, "in", wait)
		if time.Since(start) > time.Minute {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
}

func (g *Go2rtc) runOnce(ctx context.Context) error {
	if err := os.WriteFile(g.config, []byte(config(g.cameras())), 0o600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, g.bin, "-config", g.config)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			slog.Warn("go2rtc: " + Redact(sc.Text()))
		}
		io.Copy(io.Discard, pr)
	}()
	err := cmd.Run()
	pw.Close()
	return err
}

var login = regexp.MustCompile(`://[^/\s]*@`)

// Redact hides camera logins in text meant for the log.
func Redact(s string) string { return login.ReplaceAllString(s, "://***@") }

// Apply tells the running go2rtc about a new or changed camera.
func (g *Go2rtc) Apply(c store.Camera) error {
	want := streams(c)
	for name, src := range want {
		q := url.Values{"name": {name}, "src": {src}}
		if err := g.call(http.MethodPut, q); err != nil {
			return err
		}
	}
	if c.Sub == "" {
		return g.call(http.MethodDelete, url.Values{"src": {StreamName(c.ID, true)}})
	}
	return nil
}

func (g *Go2rtc) Remove(id string) error {
	err := g.call(http.MethodDelete, url.Values{"src": {StreamName(id, false)}})
	if e := g.call(http.MethodDelete, url.Values{"src": {StreamName(id, true)}}); err == nil {
		err = e
	}
	return err
}

func (g *Go2rtc) call(method string, q url.Values) error {
	req, err := http.NewRequest(method, "http://"+APIAddr+"/api/streams?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := g.client.Do(req)
	if err != nil {
		// The error would repeat the address, login included.
		return fmt.Errorf("go2rtc is not answering (%s)", method)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("go2rtc answered %s to %s", res.Status, method)
	}
	return nil
}
