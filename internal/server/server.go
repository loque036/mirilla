// Package server is Mirilla's web server: the interface and its API.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/loque036/mirilla/internal/media"
	"github.com/loque036/mirilla/internal/record"
	"github.com/loque036/mirilla/internal/store"
	"github.com/loque036/mirilla/internal/talk"
	"github.com/loque036/mirilla/internal/version"
)

const cookieName = "mirilla_session"

// Streams is the part of go2rtc the server needs.
type Streams interface {
	Apply(store.Camera) error
	Remove(id string) error
}

type Server struct {
	store   *store.Store
	streams Streams
	rec     *record.Recorder
	probe   func(ctx context.Context, address, user, pass string) (store.Info, error)
	files   fs.FS
	live    http.Handler
	play    func(ctx context.Context, c store.Camera, to io.Writer) error
	limit   limiter

	mu      sync.Mutex
	online  map[string]bool
	viewers map[*viewer]bool
	// rings is the last ring of each doorbell, listeners everybody to tell.
	rings     map[string]event
	listeners map[chan event]bool
	// talking holds the doorbells somebody is talking through.
	talking map[string]bool
}

// viewer is somebody watching live.
type viewer struct {
	token, camera string
	stop          context.CancelFunc
}

func New(st *store.Store, streams Streams, rec *record.Recorder, files fs.FS) *Server {
	target := &url.URL{Scheme: "http", Host: media.APIAddr}
	return &Server{
		store: st, streams: streams, rec: rec, probe: media.Probe, files: files, online: map[string]bool{}, viewers: map[*viewer]bool{}, talking: map[string]bool{},
		rings: map[string]event{}, listeners: map[chan event]bool{}, play: record.Live,
		live: &httputil.ReverseProxy{
			Rewrite:  func(p *httputil.ProxyRequest) { p.SetURL(target) },
			ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
		},
	}
}

func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	m.HandleFunc("GET /api/state", s.state)
	m.HandleFunc("POST /api/setup", s.setup)
	m.HandleFunc("POST /api/login", s.login)
	m.HandleFunc("POST /api/logout", s.logout)
	m.HandleFunc("PUT /api/prefs", s.user(s.prefs))
	m.HandleFunc("PUT /api/password", s.user(s.password))
	m.HandleFunc("POST /api/users", s.admin(s.saveUser))
	m.HandleFunc("PUT /api/users/{id}", s.admin(s.saveUser))
	m.HandleFunc("DELETE /api/users/{id}", s.admin(s.deleteUser))
	m.HandleFunc("POST /api/keys", s.admin(s.addKey))
	m.HandleFunc("DELETE /api/keys/{id}", s.admin(s.deleteKey))
	m.HandleFunc("GET /api/home", s.key(s.home))
	m.HandleFunc("GET /api/home/events", s.key(s.homeEvents))
	m.HandleFunc("GET /api/home/{id}/picture", s.key(s.homePicture))
	m.HandleFunc("PUT /api/home/{id}/recording", s.key(s.homeRecording))
	m.HandleFunc("GET /api/home/{id}/video", s.homeVideo)
	m.HandleFunc("GET /api/events", s.user(s.events))
	m.HandleFunc("GET /api/cameras", s.user(s.cameras))
	m.HandleFunc("GET /api/live/{id}/{quality}", s.user(s.watch))
	m.HandleFunc("GET /api/talk/{id}", s.user(s.talk))
	m.HandleFunc("POST /api/cameras", s.admin(s.saveCamera))
	m.HandleFunc("PUT /api/cameras/{id}", s.admin(s.saveCamera))
	m.HandleFunc("DELETE /api/cameras/{id}", s.admin(s.deleteCamera))
	m.HandleFunc("GET /api/recording", s.admin(s.recording))
	m.HandleFunc("PUT /api/recording", s.admin(s.setRecording))
	m.HandleFunc("PUT /api/cameras/{id}/recording", s.admin(s.recordCamera))
	m.HandleFunc("PUT /api/cameras/{id}/mask", s.admin(s.maskCamera))
	m.HandleFunc("GET /api/clips", s.user(s.clips))
	m.HandleFunc("GET /api/clips/{id}/{start}/{what}", s.user(s.clip))
	m.HandleFunc("POST /api/exports", s.user(s.startExport))
	m.HandleFunc("GET /api/exports/{id}", s.user(s.export))
	m.HandleFunc("GET /api/exports/{id}/file", s.user(s.exportFile))
	m.HandleFunc("DELETE /api/exports/{id}", s.user(s.dropExport))
	m.HandleFunc("PUT /api/order", s.admin(s.order))
	m.HandleFunc("POST /api/places", s.admin(s.savePlace))
	m.HandleFunc("PUT /api/places/{id}", s.admin(s.savePlace))
	m.HandleFunc("DELETE /api/places/{id}", s.admin(s.deletePlace))
	m.HandleFunc("POST /api/test", s.admin(s.test))
	m.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { fail(w, 404, "not_found") })
	m.Handle("/", http.FileServerFS(s.files))

	// Refuse changes asked for by other websites.
	safe := http.NewCrossOriginProtection().Handler(m)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; frame-ancestors 'self'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		safe.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}

func read(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		fail(w, 400, "bad_request")
		return false
	}
	return true
}

func (s *Server) broken(w http.ResponseWriter, what string, err error) {
	slog.Error(what, "err", err)
	fail(w, 500, "server")
}

/* users */

type userKey struct{}

func (s *Server) current(r *http.Request) (store.User, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return store.User{}, false
	}
	return s.store.Session(c.Value)
}

func (s *Server) user(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.current(r)
		if !ok {
			fail(w, 401, "login_needed")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	}
}

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return s.user(func(w http.ResponseWriter, r *http.Request) {
		if u, _ := r.Context().Value(userKey{}).(store.User); !u.Admin {
			fail(w, 403, "not_allowed")
			return
		}
		next(w, r)
	})
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"setup": s.store.NeedsSetup(), "now": time.Now().UnixMilli()}
	if u, ok := s.current(r); ok {
		out["user"] = map[string]any{"name": u.Name, "admin": u.Admin, "recordings": u.MaySeeRecordings(), "prefs": u.Prefs}
		out["version"] = version.Number
	}
	reply(w, 200, out)
}

type credentials struct{ Name, Password string }

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !read(w, r, &c) {
		return
	}
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" || len(c.Name) > 60 || len(c.Password) < 8 || len(c.Password) > 200 {
		fail(w, 400, "weak_password")
		return
	}
	if err := s.store.Setup(c.Name, c.Password); errors.Is(err, store.ErrSetupDone) {
		fail(w, 409, "setup_done")
		return
	} else if err != nil {
		s.broken(w, "setup", err)
		return
	}
	s.startSession(w, r, c)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !read(w, r, &c) {
		return
	}
	if len(c.Password) > 200 {
		fail(w, 401, "wrong_login")
		return
	}
	if !s.limit.allow() {
		fail(w, 429, "too_many")
		return
	}
	s.startSession(w, r, c)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, c credentials) {
	token, ok, err := s.store.Login(c.Name, c.Password)
	if err != nil {
		s.broken(w, "login", err)
		return
	}
	if !ok {
		s.limit.failed()
		fail(w, 401, "wrong_login")
		return
	}
	setCookie(w, r, token, int(store.SessionLife.Seconds()))
	reply(w, 200, map[string]bool{"ok": true})
}

func setCookie(w http.ResponseWriter, r *http.Request, value string, age int) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: value, Path: "/", MaxAge: age, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		if err := s.store.Logout(c.Value); err != nil {
			s.broken(w, "logout", err)
			return
		}
		s.recheck()
	}
	setCookie(w, r, "", -1)
	reply(w, 200, map[string]bool{"ok": true})
}

func (s *Server) prefs(w http.ResponseWriter, r *http.Request) {
	var p map[string]any
	if !read(w, r, &p) {
		return
	}
	b, _ := json.Marshal(p)
	if len(b) > 4096 {
		fail(w, 400, "bad_request")
		return
	}
	u, _ := r.Context().Value(userKey{}).(store.User)
	if err := s.store.SetPrefs(u.Name, b); err != nil {
		s.broken(w, "prefs", err)
		return
	}
	reply(w, 200, map[string]bool{"ok": true})
}

func goodPassword(p string) bool { return len(p) >= 8 && len(p) <= 200 }

func token(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// password lets people change their own password.
func (s *Server) password(w http.ResponseWriter, r *http.Request) {
	var f struct{ Old, Password string }
	if !read(w, r, &f) {
		return
	}
	if !goodPassword(f.Password) {
		fail(w, 400, "weak_password")
		return
	}
	if len(f.Old) > 200 || !s.limit.allow() {
		fail(w, 429, "too_many")
		return
	}
	u, _ := r.Context().Value(userKey{}).(store.User)
	ok, err := s.store.SetPassword(u.ID, f.Old, f.Password, token(r))
	if err != nil {
		s.broken(w, "password", err)
		return
	}
	if !ok {
		s.limit.failed()
		fail(w, 400, "wrong_password")
		return
	}
	s.recheck()
	reply(w, 200, map[string]bool{"ok": true})
}

// userView is a user without anything secret.
type userView struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Lang    string   `json:"lang"`
	Admin   bool     `json:"admin"`
	Limited bool     `json:"limited"`
	Places  []string `json:"places"`

	Recordings bool `json:"recordings"`
}

func viewUser(u store.User) userView {
	return userView{u.ID, u.Name, u.Lang(), u.Admin, u.Limited, append([]string{}, u.Places...), u.MaySeeRecordings()}
}

func goodLang(l string) bool {
	return l == "auto" || (len(l) == 2 && strings.Trim(l, "abcdefghijklmnopqrstuvwxyz") == "")
}

func (s *Server) saveUser(w http.ResponseWriter, r *http.Request) {
	var f store.UserForm
	if !read(w, r, &f) {
		return
	}
	f.ID, f.Name = r.PathValue("id"), strings.TrimSpace(f.Name)
	switch {
	case f.Name == "" || len(f.Name) > 60:
		fail(w, 400, "bad_user_name")
		return
	case !goodPassword(f.Password) && (f.ID == "" || f.Password != ""):
		fail(w, 400, "weak_password")
		return
	case !goodLang(f.Lang):
		fail(w, 400, "bad_request")
		return
	case f.Limited && !f.Admin && len(f.Places) == 0:
		fail(w, 400, "choose_place")
		return
	}
	u, err := s.store.SaveUser(f, token(r))
	if s.userError(w, err) {
		return
	}
	s.recheck()
	reply(w, 200, viewUser(u))
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if u, _ := r.Context().Value(userKey{}).(store.User); u.ID == id {
		fail(w, 409, "own_user")
		return
	}
	if s.userError(w, s.store.DeleteUser(id)) {
		return
	}
	s.recheck()
	reply(w, 200, map[string]bool{"ok": true})
}

func (s *Server) userError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrUserTaken), errors.Is(err, store.ErrLastAdmin):
		fail(w, 409, err.Error())
	case errors.Is(err, store.ErrNotFound):
		fail(w, 404, "user_not_found")
	default:
		s.broken(w, "save user", err)
	}
	return true
}

// limiter slows down password guessing: after 10 wrong tries, wait a minute.
type limiter struct {
	mu    sync.Mutex
	wrong int
	since time.Time
}

func (l *limiter) allow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.since) > time.Minute {
		l.wrong = 0
	}
	return l.wrong < 10
}

func (l *limiter) failed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.wrong++
	l.since = time.Now()
}

/* cameras */

type cameraView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	PlaceID     string     `json:"placeId"`
	TZ          string     `json:"tz"`
	Online      bool       `json:"online"`
	HasSub      bool       `json:"hasSub"`
	Info        store.Info `json:"info"`
	Main        string     `json:"main,omitempty"`
	Sub         string     `json:"sub,omitempty"`
	User        string     `json:"user,omitempty"`
	HasPassword bool       `json:"hasPassword,omitempty"`
	Shape       string     `json:"shape"`
	Fit         string     `json:"fit"`
	// Moving means that something moves and is being recorded.
	Moving      bool `json:"moving"`
	Record      bool `json:"record"`
	Always      bool `json:"always"`
	Sensitivity int  `json:"sensitivity,omitempty"`
	// Mask is where movement doesn't count.
	Mask store.Mask `json:"mask,omitempty"`
	// Doorbell is the address the doorbell rings from.
	Doorbell string `json:"doorbell,omitempty"`
	// Talk means that visitors can be talked to.
	Talk bool `json:"talk"`
}

func (s *Server) view(c store.Camera, admin bool) cameraView {
	s.mu.Lock()
	on, known := s.online[c.ID]
	s.mu.Unlock()
	v := cameraView{ID: c.ID, Name: c.Name, PlaceID: c.PlaceID, TZ: c.TZ, Online: on || !known, HasSub: c.Sub != "", Info: c.Info, Shape: c.Shape, Fit: c.Fit, Record: c.Record, Always: c.Always, Moving: s.rec.Status()[c.ID].Moving, Talk: c.CanTalk()}
	if admin {
		v.Sensitivity, v.Mask, v.Doorbell = c.Sensitivity, c.Mask, c.Doorbell
		v.Main, v.Sub, v.User, v.HasPassword = c.Main, c.Sub, c.User, c.Pass != ""
	}
	return v
}

func (s *Server) cameras(w http.ResponseWriter, r *http.Request) {
	u, _ := r.Context().Value(userKey{}).(store.User)
	out := []cameraView{}
	for _, c := range s.store.Cameras() {
		if u.MaySee(c) {
			out = append(out, s.view(c, u.Admin))
		}
	}
	places := []store.Place{}
	for _, p := range s.store.Places() {
		if u.MaySee(store.Camera{PlaceID: p.ID}) {
			places = append(places, p)
		}
	}
	all := map[string]any{"now": time.Now().UnixMilli(), "cameras": out, "places": places, "admin": u.Admin, "recordings": u.MaySeeRecordings(), "version": version.Number}
	if u.Admin {
		users := []userView{}
		for _, x := range s.store.Users() {
			users = append(users, viewUser(x))
		}
		all["users"] = users
		keys := []keyView{}
		for _, k := range s.store.Keys() {
			keys = append(keys, keyView{k.ID, k.Name, k.Made.UnixMilli()})
		}
		all["keys"] = keys
	}
	reply(w, 200, all)
}

type cameraForm struct {
	ID, Name, PlaceID, TZ, Main, Sub, User, Password string
	// NewPlace asks for a place with this name, using TZ, to put the camera in.
	NewPlace   string
	Shape, Fit string
	Doorbell   string
	// TalkPassword is the password of the Tapo account. Blank keeps the old one.
	TalkPassword string
}

// camera turns a filled-in form into a camera. A login typed inside the address
// is moved to its own place. A blank password keeps the saved one, but only for
// the same host: a saved password is never sent anywhere new.
func (s *Server) camera(f cameraForm) (store.Camera, error) {
	c := store.Camera{ID: f.ID, Name: strings.TrimSpace(f.Name), PlaceID: f.PlaceID, TZ: f.TZ, User: f.User, Pass: f.Password, Shape: f.Shape, Fit: f.Fit, Doorbell: strings.TrimSpace(f.Doorbell)}
	if f.TalkPassword != "" {
		c.Talk = talk.Secret(f.TalkPassword)
	}
	main, user, pass, err := media.ParseAddress(f.Main)
	if err != nil {
		return c, err
	}
	c.Main = main
	if user != "" {
		c.User, c.Pass = user, pass
	}
	if strings.TrimSpace(f.Sub) != "" {
		if c.Sub, _, _, err = media.ParseAddress(f.Sub); err != nil {
			return c, err
		}
	}
	if f.ID != "" {
		old, ok := s.store.Camera(f.ID)
		if !ok {
			return c, store.ErrNotFound
		}
		if c.Pass == "" && old.Pass != "" && c.User == old.User {
			host := media.Host(old.Main)
			if media.Host(c.Main) != host || (c.Sub != "" && media.Host(c.Sub) != host && c.Sub != old.Sub) {
				return c, errors.New("password_again")
			}
			c.Pass = old.Pass
		}
		if c.Talk == "" && old.Talk != "" && c.Doorbell != "" {
			if c.Doorbell != old.Doorbell {
				return c, errors.New("talk_password_again")
			}
			c.Talk = old.Talk
		}
	}
	return c, nil
}

func (s *Server) test(w http.ResponseWriter, r *http.Request) {
	var f cameraForm
	if !read(w, r, &f) {
		return
	}
	c, err := s.camera(f)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	c, err = s.inspect(r.Context(), c)
	if err != nil {
		fail(w, 422, err.Error())
		return
	}
	reply(w, 200, map[string]any{"main": c.Info, "sub": c.SubInf})
}

// inspect tests both streams at the same time.
func (s *Server) inspect(ctx context.Context, c store.Camera) (store.Camera, error) {
	var wg sync.WaitGroup
	var subErr error
	if c.Sub != "" {
		wg.Go(func() { c.SubInf, subErr = s.probe(ctx, c.Sub, c.User, c.Pass) })
	}
	info, err := s.probe(ctx, c.Main, c.User, c.Pass)
	wg.Wait()
	c.Info = info
	if err != nil {
		return c, err
	}
	if subErr != nil {
		return c, errors.New("sub_" + subErr.Error())
	}
	return c, nil
}

func (s *Server) saveCamera(w http.ResponseWriter, r *http.Request) {
	var f cameraForm
	if !read(w, r, &f) {
		return
	}
	f.ID = r.PathValue("id")
	c, err := s.camera(f)
	if err != nil {
		code := 400
		if errors.Is(err, store.ErrNotFound) {
			code = 404
		}
		fail(w, code, err.Error())
		return
	}
	if !goodName(c.Name) {
		fail(w, 400, "bad_name")
		return
	}
	if !goodDoorbell(c) || (c.Talk != "" && c.Doorbell == "") {
		fail(w, 400, "bad_doorbell")
		return
	}
	if c.Shape == "" {
		c.Fit = ""
	} else if !slices.Contains([]string{"16:9", "4:3"}, c.Shape) || !slices.Contains([]string{"whole", "crop", "stretch"}, c.Fit) {
		fail(w, 400, "bad_request")
		return
	}
	places := s.store.Places()
	newPlace := store.Place{Name: strings.TrimSpace(f.NewPlace), TZ: c.TZ}
	switch {
	case newPlace.Name != "":
		if err := checkPlace(newPlace); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if slices.ContainsFunc(places, func(p store.Place) bool { return strings.EqualFold(p.Name, newPlace.Name) }) {
			fail(w, 409, store.ErrNameTaken.Error())
			return
		}
	case c.PlaceID != "":
		if !slices.ContainsFunc(places, func(p store.Place) bool { return p.ID == c.PlaceID }) {
			fail(w, 404, "place_not_found")
			return
		}
	case !goodZone(c.TZ):
		fail(w, 400, "bad_time_zone")
		return
	}

	old, exists := s.store.Camera(f.ID)
	same := exists && old.Main == c.Main && old.Sub == c.Sub && old.User == c.User && old.Pass == c.Pass
	if same {
		c.Info, c.SubInf = old.Info, old.SubInf
	} else if c, err = s.inspect(r.Context(), c); err != nil {
		fail(w, 422, err.Error())
		return
	}
	if c.Talk != "" && c.Talk != old.Talk {
		if err := talk.Check(r.Context(), c.Doorbell, c.Talk); err != nil {
			fail(w, 422, err.Error())
			return
		}
	}
	// Only now, so that a camera that fails its test doesn't leave a place behind.
	if newPlace.Name != "" {
		if newPlace, err = s.store.SavePlace(newPlace); errors.Is(err, store.ErrNameTaken) {
			fail(w, 409, err.Error())
			return
		} else if err != nil {
			s.broken(w, "save place", err)
			return
		}
		c.PlaceID = newPlace.ID
	}
	if c, err = s.store.SaveCamera(c); err != nil {
		s.broken(w, "save camera", err)
		return
	}
	if !same {
		if err := s.streams.Apply(c); err != nil {
			s.broken(w, "apply camera", err)
			return
		}
	}
	s.rec.Sync()
	s.recheck() // it may have moved to another place
	reply(w, 200, s.view(c, true))
}

func (s *Server) deleteCamera(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteCamera(id); errors.Is(err, store.ErrNotFound) {
		fail(w, 404, "not_found")
		return
	} else if err != nil {
		s.broken(w, "delete camera", err)
		return
	}
	if err := s.streams.Remove(id); err != nil {
		slog.Warn("remove stream", "err", err)
	}
	s.rec.Sync()
	s.recheck()
	reply(w, 200, map[string]bool{"ok": true})
}

// order sorts the cameras.
func (s *Server) order(w http.ResponseWriter, r *http.Request) {
	var f struct{ Cameras []string }
	if !read(w, r, &f) {
		return
	}
	if err := s.store.OrderCameras(f.Cameras); errors.Is(err, store.ErrOrder) {
		fail(w, 409, err.Error())
		return
	} else if err != nil {
		s.broken(w, "order cameras", err)
		return
	}
	reply(w, 200, map[string]bool{"ok": true})
}

/* places */

func goodName(n string) bool { return n != "" && len(n) <= 80 }

func goodZone(tz string) bool {
	_, err := time.LoadLocation(tz)
	return err == nil && tz != "" && tz != "Local"
}

func checkPlace(p store.Place) error {
	if !goodName(p.Name) {
		return errors.New("bad_place_name")
	}
	if !goodZone(p.TZ) {
		return errors.New("bad_time_zone")
	}
	return nil
}

func (s *Server) savePlace(w http.ResponseWriter, r *http.Request) {
	var f struct{ Name, TZ string }
	if !read(w, r, &f) {
		return
	}
	p := store.Place{ID: r.PathValue("id"), Name: strings.TrimSpace(f.Name), TZ: f.TZ}
	if err := checkPlace(p); err != nil {
		fail(w, 400, err.Error())
		return
	}
	p, err := s.store.SavePlace(p)
	switch {
	case errors.Is(err, store.ErrNameTaken):
		fail(w, 409, err.Error())
	case errors.Is(err, store.ErrNotFound):
		fail(w, 404, "place_not_found")
	case err != nil:
		s.broken(w, "save place", err)
	default:
		reply(w, 200, p)
	}
}

func (s *Server) deletePlace(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeletePlace(r.PathValue("id")); errors.Is(err, store.ErrNotFound) {
		fail(w, 404, "place_not_found")
		return
	} else if err != nil {
		s.broken(w, "delete place", err)
		return
	}
	s.recheck()
	reply(w, 200, map[string]bool{"ok": true})
}

/* live */

func (s *Server) mayWatch(token, camera string) bool {
	u, ok := s.store.Session(token)
	if !ok {
		return false
	}
	c, ok := s.store.Camera(camera)
	return ok && u.MaySee(c)
}

// recheck stops the video of everybody who may no longer watch it. Call it after
// any change to users, sessions, places or cameras.
func (s *Server) recheck() {
	s.mu.Lock()
	all := make([]*viewer, 0, len(s.viewers))
	for v := range s.viewers {
		all = append(all, v)
	}
	s.mu.Unlock()
	for _, v := range all {
		if !s.mayWatch(v.token, v.camera) {
			v.stop()
		}
	}
}

// enter lets somebody in to a camera, or answers why not. The context ends when
// they may no longer be there. Call done in either case.
func (s *Server) enter(w http.ResponseWriter, r *http.Request) (c store.Camera, ctx context.Context, done func(), ok bool) {
	// Listed first and checked after, so that no change can slip in between.
	ctx, stop := context.WithCancel(r.Context())
	v := &viewer{token: token(r), camera: r.PathValue("id"), stop: stop}
	s.mu.Lock()
	s.viewers[v] = true
	s.mu.Unlock()
	done = func() {
		stop()
		s.mu.Lock()
		delete(s.viewers, v)
		s.mu.Unlock()
	}
	c, known := s.store.Camera(v.camera)
	if !known || !s.mayWatch(v.token, v.camera) {
		fail(w, 404, "not_found")
		return c, ctx, done, false
	}
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			fail(w, 403, "not_allowed")
			return c, ctx, done, false
		}
	}
	return c, ctx, done, true
}

// watch hands a viewer's connection to go2rtc. The stream name comes from the
// saved camera, never from the browser.
func (s *Server) watch(w http.ResponseWriter, r *http.Request) {
	c, ctx, done, ok := s.enter(w, r)
	defer done()
	if !ok {
		return
	}
	sub := r.PathValue("quality") == "sub" && c.Sub != ""
	out := r.Clone(ctx)
	out.URL = &url.URL{Path: "/api/ws", RawQuery: url.Values{"src": {media.StreamName(c.ID, sub)}}.Encode()}
	out.Header.Del("Cookie")
	out.Header.Del("Origin")
	s.live.ServeHTTP(w, out)
}

// Watch keeps track of which cameras answer. It only opens and closes a
// connection, so cameras nobody is watching don't have to send video.
func (s *Server) Watch(ctx context.Context) {
	for {
		var wg sync.WaitGroup
		for _, c := range s.store.Cameras() {
			wg.Go(func() {
				ok := answers(ctx, media.Host(c.Main)) || answers(ctx, media.Host(c.Main))
				if ctx.Err() != nil {
					return
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				if was, known := s.online[c.ID]; ok != was || !known {
					slog.Info("camera", "name", c.Name, "online", ok)
				}
				s.online[c.ID] = ok
			})
		}
		wg.Wait()
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
	}
}

func answers(ctx context.Context, host string) bool {
	d := net.Dialer{Timeout: 4 * time.Second}
	c, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
