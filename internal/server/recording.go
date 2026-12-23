package server

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/loque036/mirilla/internal/record"
	"github.com/loque036/mirilla/internal/store"
)

// recording tells how recording is set up and what it is doing right now.
func (s *Server) recording(w http.ResponseWriter, _ *http.Request) {
	used, free := s.rec.Library.Space()
	reply(w, 200, map[string]any{"settings": s.store.Recording(), "used": used, "free": free, "shrink": s.rec.Library.CanSqueeze(), "cameras": s.rec.Status()})
}

func (s *Server) setRecording(w http.ResponseWriter, r *http.Request) {
	var f store.Recording
	if !read(w, r, &f) {
		return
	}
	if f.Size == "" { // a page from before this could be chosen
		f.Size = s.store.Recording().Size
	}
	if _, ok := record.Sizes[f.Size]; !ok || f.Days < 1 || f.Days > 365 || f.Before < 1 || f.Before > 30 || f.After < 3 || f.After > 120 || f.Minutes < 1 || f.Minutes > 60 {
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
		Record, Always bool
		Sensitivity    int
	}
	if !read(w, r, &f) {
		return
	}
	if f.Sensitivity < 1 || f.Sensitivity > 10 {
		fail(w, 400, "bad_request")
		return
	}
	if err := s.store.RecordCamera(r.PathValue("id"), f.Record, f.Always, f.Sensitivity); errors.Is(err, store.ErrNotFound) {
		fail(w, 404, "not_found")
		return
	} else if err != nil {
		s.broken(w, "record camera", err)
		return
	}
	s.rec.Sync()
	reply(w, 200, map[string]bool{"ok": true})
}

// maskCamera changes in which parts of the picture movement doesn't count.
func (s *Server) maskCamera(w http.ResponseWriter, r *http.Request) {
	var f struct{ Mask string }
	if !read(w, r, &f) {
		return
	}
	m, ok := store.ParseMask(f.Mask)
	if !ok {
		fail(w, 400, "bad_request")
		return
	}
	if err := s.store.MaskCamera(r.PathValue("id"), m); errors.Is(err, store.ErrNotFound) {
		fail(w, 404, "not_found")
		return
	} else if err != nil {
		s.broken(w, "mask camera", err)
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
	end := day.AddDate(0, 0, 1)
	out := []record.Clip{}
	for _, c := range s.store.Cameras() {
		if !u.MaySee(c) || (only != "" && c.ID != only) {
			continue
		}
		out = append(out, s.rec.Library.Clips(c.ID, day, end)...)
	}
	slices.SortStableFunc(out, func(a, b record.Clip) int { return int(b.Start - a.Start) })
	reply(w, 200, map[string]any{"clips": out, "from": day.UnixMilli(), "to": end.UnixMilli()})
}

// clip sends a recording or its picture. The file is looked up in the library,
// so nothing the browser sends ends up in a path. A picture is the clip's own,
// or with ?at= the one after that many seconds.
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
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(path)}))
	default:
		ok = false
	}
	if at := r.URL.Query().Get("at"); ok && at != "" && kind == "image/jpeg" {
		seconds, err := strconv.Atoi(at)
		if err != nil || seconds < 0 {
			fail(w, 400, "bad_request")
			return
		}
		b, err := s.rec.Library.Preview(r.Context(), c.ID, start, time.Duration(seconds)*time.Second)
		if err != nil {
			fail(w, 404, "clip_not_found")
			return
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Write(b)
		return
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

/* downloads that have to be made first: a part of a recording, or with the clock */

func (s *Server) startExport(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(userKey{}).(store.User)
	var f struct {
		Camera, Clock string
		From, To      int64
	}
	if !read(w, r, &f) {
		return
	}
	c, ok := s.store.Camera(f.Camera)
	if !ok || !u.MaySeeRecordings() || !u.MaySee(c) {
		fail(w, 404, "clip_not_found")
		return
	}
	zone, err := time.LoadLocation(c.TZ)
	if err != nil || f.From >= f.To || !slices.Contains([]string{"left", "right", "off"}, f.Clock) {
		fail(w, 400, "bad_request")
		return
	}
	id, err := s.rec.Library.StartExport(record.Request{Owner: u.ID, Camera: c.ID, Name: c.Name, Zone: zone, From: f.From, To: f.To, Clock: f.Clock})
	switch {
	case errors.Is(err, record.ErrBusy):
		fail(w, 429, "export_busy")
	case err != nil:
		fail(w, 404, "clip_not_found")
	default:
		reply(w, 200, map[string]string{"id": id})
	}
}

func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(userKey{}).(store.User)
	done, _, file, err := s.rec.Library.Export(u.ID, r.PathValue("id"))
	if err != nil {
		fail(w, 404, "export_failed")
		return
	}
	reply(w, 200, map[string]any{"done": done, "ready": file != ""})
}

func (s *Server) exportFile(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(userKey{}).(store.User)
	_, name, file, err := s.rec.Library.Export(u.ID, r.PathValue("id"))
	if err != nil || file == "" {
		fail(w, 404, "export_failed")
		return
	}
	f, err := os.Open(file)
	if err != nil {
		fail(w, 404, "export_failed")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	http.ServeContent(w, r, "", time.Time{}, f)
}

func (s *Server) dropExport(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(userKey{}).(store.User)
	s.rec.Library.DropExport(u.ID, r.PathValue("id"))
	reply(w, 200, map[string]bool{"ok": true})
}
