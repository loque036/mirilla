package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/loque036/mirilla/internal/store"
)

// event is something that just happened, for everybody who has Mirilla open.
type event struct {
	Type   string `json:"type"`
	Camera string `json:"camera"`
	Name   string `json:"name"`
	At     int64  `json:"at"`
}

const (
	// ringAgain is how long further packets belong to the same press.
	ringAgain = 4 * time.Second
	// ringFresh is how long a ring is still worth telling somebody who connects.
	ringFresh = 30 * time.Second
)

// Rang tells everybody that the doorbell with this address rang.
func (s *Server) Rang(a netip.Addr) {
	known := false
	for _, c := range s.store.Cameras() {
		if d, err := netip.ParseAddr(c.Doorbell); err != nil || d != a {
			continue
		}
		known = true
		now := time.Now()
		s.mu.Lock()
		if now.Sub(time.UnixMilli(s.rings[c.ID].At)) < ringAgain {
			s.mu.Unlock()
			continue
		}
		e := event{"ring", c.ID, c.Name, now.UnixMilli()}
		s.rings[c.ID] = e
		for ch := range s.listeners {
			select {
			case ch <- e:
			default: // too slow to keep up
			}
		}
		s.mu.Unlock()
		slog.Info("the doorbell rang", "camera", c.Name)
		s.rec.Moved(c.ID)
	}
	if !known {
		slog.Info("an unknown doorbell rang", "address", a)
	}
}

// events keeps a connection open and sends what happens.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	s.tell(w, r, func() bool { _, ok := s.current(r); return ok }, func(camera string) bool { return s.mayWatch(token(r), camera) }, nil)
}

// tell keeps a connection open for as long as welcome says so. With state, it
// also sends that, at first and whenever it has changed.
func (s *Server) tell(w http.ResponseWriter, r *http.Request, welcome func() bool, mayHear func(camera string) bool, state func() []byte) {
	ch := make(chan event, 16)
	s.mu.Lock()
	s.listeners[ch] = true
	for _, e := range s.rings {
		if time.Since(time.UnixMilli(e.At)) < ringFresh && len(ch) < cap(ch) {
			ch <- e
		}
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.listeners, ch)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no") // nginx would hold it back
	out := http.NewResponseController(w)
	send := func(text string) bool {
		out.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := fmt.Fprint(w, text)
		return err == nil && out.Flush() == nil
	}
	if !send(": hello\n\n") {
		return
	}
	var last []byte
	var look <-chan time.Time
	news := func() bool {
		now := state()
		if bytes.Equal(now, last) {
			return true
		}
		last = now
		return send(fmt.Sprintf("data: %s\n\n", now))
	}
	if state != nil {
		if !news() {
			return
		}
		often := time.NewTicker(500 * time.Millisecond)
		defer often.Stop()
		look = often.C
	}
	alive := time.NewTicker(20 * time.Second)
	defer alive.Stop()
	for {
		text := ": still here\n\n"
		select {
		case <-r.Context().Done():
			return
		case <-look:
			if !news() {
				return
			}
			continue
		case <-alive.C:
			if !welcome() {
				return // logged out
			}
		case e := <-ch:
			if !mayHear(e.Camera) {
				continue
			}
			b, _ := json.Marshal(e)
			text = fmt.Sprintf("data: %s\n\n", b)
		}
		if !send(text) {
			return
		}
	}
}

// goodDoorbell accepts no address, or a numeric one.
func goodDoorbell(c store.Camera) bool {
	a, err := netip.ParseAddr(c.Doorbell)
	return c.Doorbell == "" || (err == nil && a.Is4())
}
