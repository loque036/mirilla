package server

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/loque036/mirilla/internal/record"
	"github.com/loque036/mirilla/internal/store"
)

// recording tells how recording is set up and what it is doing right now.
func (s *Server) recording(w http.ResponseWriter, _ *http.Request) {
	used, free := s.rec.Library.Space()
	reply(w, 200, map[string]any{"settings": s.store.Recording(), "used": used, "free": free, "cameras": s.rec.Status()})
}

func (s *Server) setRecording(w http.ResponseWriter, r *http.Request) {
	var f store.Recording
	if !read(w, r, &f) {
		return
	}
	if f.Days < 1 || f.Days > 365 || f.Before < 1 || f.Before > 30 || f.After < 3 || f.After > 120 {
		fail(w, 400, "bad_request")
		return
	}
	if err := s.store.SetRecording(f); err != nil {
		s.broken(w, "recording settings", err)
		return
	}
	reply(w, 200, map[string]bool{"ok": true})
}

func (s *Server) recordCamera(w http.ResponseWriter, r *http.Request) {
	var f struct {
		Record      bool
		Sensitivity int
	}
	if !read(w, r, &f) {
		return
	}
	if f.Sensitivity < 1 || f.Sensitivity > 10 {
		fail(w, 400, "bad_request")
		return
	}
	if err := s.store.RecordCamera(r.PathValue("id"), f.Record, f.Sensitivity); errors.Is(err, store.ErrNotFound) {
		fail(w, 404, "not_found")
		return
	} else if err != nil {
		s.broken(w, "record camera", err)
		return
	}
	s.rec.Sync()
	reply(w, 200, map[string]bool{"ok": true})
}

// clips lists the recordings of one day, newest first. The day begins at
// midnight in the time zone asked for.
func (s *Server) clips(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(userKey{}).(store.User)
	if !u.MaySeeRecordings() {
		fail(w, 403, "not_allowed")
		return
	}
	q := r.URL.Query()
	only := q.Get("camera")
	zone, err := time.LoadLocation(q.Get("zone"))
	if err != nil {
		fail(w, 400, "bad_request")
		return
	}
	day, err := time.ParseInLocation(time.DateOnly, q.Get("day"), zone)
	if err != nil {
		fail(w, 400, "bad_request")
		return
	}
	out := []record.Clip{}
	for _, c := range s.store.Cameras() {
		if !u.MaySee(c) || (only != "" && c.ID != only) {
			continue
		}
		out = append(out, s.rec.Library.Clips(c.ID, day, day.AddDate(0, 0, 1))...)
	}
	slices.SortStableFunc(out, func(a, b record.Clip) int { return int(b.Start - a.Start) })
	reply(w, 200, map[string]any{"clips": out})
}

// clip sends a recording or its picture. The file is looked up in the library,
// so nothing the browser sends ends up in a path.
func (s *Server) clip(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(userKey{}).(store.User)
	c, ok := s.store.Camera(r.PathValue("id"))
	start, err := strconv.ParseInt(r.PathValue("start"), 10, 64)
	if !ok || err != nil || !u.MaySeeRecordings() || !u.MaySee(c) {
		fail(w, 404, "clip_not_found")
		return
	}
	path, picture, ok := s.rec.Library.Files(c.ID, start)
	kind := "video/mp4"
	switch r.PathValue("what") {
	case "video":
	case "picture":
		path, kind = picture, "image/jpeg"
	case "download":
		at := time.UnixMilli(start)
		if zone, err := time.LoadLocation(c.TZ); err == nil {
			at = at.In(zone)
		}
		name := c.Name + " " + at.Format("2006-01-02 15-04-05") + ".mp4"
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	default:
		ok = false
	}
	var f *os.File
	if ok {
		f, err = os.Open(path)
	}
	if !ok || err != nil {
		w.Header().Del("Content-Disposition")
		fail(w, 404, "clip_not_found")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, "", time.UnixMilli(start), f)
}
