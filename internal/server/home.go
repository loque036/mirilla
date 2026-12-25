package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/loque036/mirilla/internal/media"
	"github.com/loque036/mirilla/internal/store"
	"github.com/loque036/mirilla/internal/version"
)

/* access keys, and what programs at home such as Home Assistant can do with them */

type keyView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Made int64  `json:"made"`
}

func (s *Server) addKey(w http.ResponseWriter, r *http.Request) {
	var f struct{ Name string }
	if !read(w, r, &f) {
		return
	}
	if f.Name = strings.TrimSpace(f.Name); !goodName(f.Name) {
		fail(w, 400, "bad_key_name")
		return
	}
	k, secret, err := s.store.AddKey(f.Name)
	if errors.Is(err, store.ErrTooManyKeys) {
		fail(w, 409, err.Error())
		return
	} else if err != nil {
		s.broken(w, "add key", err)
		return
	}
	reply(w, 200, map[string]string{"id": k.ID, "key": secret})
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteKey(r.PathValue("id")); errors.Is(err, store.ErrNotFound) {
		fail(w, 404, "not_found")
		return
	} else if err != nil {
		s.broken(w, "delete key", err)
		return
	}
	reply(w, 200, map[string]bool{"ok": true})
}

type keyKey struct{}

// key lets in whoever brings an access key.
func (s *Server) key(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		k, ok := s.keyOf(r)
		if !ok {
			fail(w, 401, "key_needed")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), keyKey{}, k)))
	}
}

func (s *Server) keyOf(r *http.Request) (store.Key, bool) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || secret == "" {
		return store.Key{}, false
	}
	return s.store.Key(secret)
}

type homeCamera struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Place    string `json:"place"`
	Online   bool   `json:"online"`
	Record   bool   `json:"record"`
	Always   bool   `json:"always"`
	Moving   bool   `json:"moving"`
	Doorbell bool   `json:"doorbell"`
	// Video is where its live video is, ready to be opened.
	Video string `json:"video"`
}

func (s *Server) homeView(k store.Key) map[string]any {
	places := map[string]string{}
	for _, p := range s.store.Places() {
		places[p.ID] = p.Name
	}
	status := s.rec.Status()
	out := []homeCamera{}
	for _, c := range s.store.Cameras() {
		s.mu.Lock()
		on, known := s.online[c.ID]
		s.mu.Unlock()
		out = append(out, homeCamera{
			ID: c.ID, Name: c.Name, Place: places[c.PlaceID], Online: on || !known, Record: c.Record, Always: c.Always,
			Moving: status[c.ID].Moving, Doorbell: c.Doorbell != "",
			Video: "/api/home/" + url.PathEscape(c.ID) + "/video?ticket=" + k.Ticket(c.ID),
		})
	}
	return map[string]any{"type": "home", "id": s.store.HomeID(), "version": version.Number, "cameras": out}
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	k, _ := r.Context().Value(keyKey{}).(store.Key)
	reply(w, 200, s.homeView(k))
}

// homeEvents tells what changes, and when a doorbell rings.
func (s *Server) homeEvents(w http.ResponseWriter, r *http.Request) {
	k, _ := r.Context().Value(keyKey{}).(store.Key)
	s.tell(w, r, func() bool { _, ok := s.keyOf(r); return ok }, func(string) bool { return true }, func() []byte {
		b, _ := json.Marshal(s.homeView(k))
		return b
	})
}

func (s *Server) homePicture(w http.ResponseWriter, r *http.Request) {
	c, ok := s.store.Camera(r.PathValue("id"))
	if !ok {
		fail(w, 404, "not_found")
		return
	}
	b, err := s.rec.Picture(r.Context(), c)
	if err != nil {
		if r.Context().Err() == nil {
			slog.Debug("no picture", "camera", c.Name, "err", err)
		}
		fail(w, 503, "no_picture")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func (s *Server) homeRecording(w http.ResponseWriter, r *http.Request) {
	var f struct{ Record *bool }
	if !read(w, r, &f) {
		return
	}
	c, ok := s.store.Camera(r.PathValue("id"))
	if !ok {
		fail(w, 404, "not_found")
		return
	}
	if f.Record == nil {
		fail(w, 400, "bad_request")
		return
	}
	if *f.Record != c.Record {
		if err := s.store.SwitchRecording(c.ID, *f.Record); err != nil {
			s.broken(w, "record camera", err)
			return
		}
		s.rec.Sync()
	}
	reply(w, 200, map[string]bool{"ok": true})
}

// homeVideo is opened by video players, which only know an address. The ticket
// in it is good for one camera.
func (s *Server) homeVideo(w http.ResponseWriter, r *http.Request) {
	id, ticket := r.PathValue("id"), r.URL.Query().Get("ticket")
	c, ok := s.store.Camera(id)
	if !ok || !s.store.GoodTicket(ticket, id) {
		fail(w, 401, "key_needed")
		return
	}
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	go func() {
		again := time.NewTicker(10 * time.Second)
		defer again.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-again.C:
				if !s.store.GoodTicket(ticket, id) {
					stop() // the key was removed
				}
			}
		}
	}()
	out := &flowing{ResponseWriter: w}
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := s.play(ctx, c, out); err != nil && !out.began && r.Context().Err() == nil {
		slog.Warn("no live video", "camera", c.Name, "err", media.Redact(err.Error()))
		w.Header().Del("Cache-Control")
		fail(w, 503, "no_video")
	}
}

// flowing sends everything on straight away.
type flowing struct {
	http.ResponseWriter
	began bool
}

func (f *flowing) Write(b []byte) (int, error) {
	f.began = true
	c := http.NewResponseController(f.ResponseWriter)
	c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	n, err := f.ResponseWriter.Write(b)
	if err == nil {
		err = c.Flush()
	}
	return n, err
}
