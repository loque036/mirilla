package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/media"
	"github.com/loque036/mirilla/internal/record"
	"github.com/loque036/mirilla/internal/store"
	"github.com/loque036/mirilla/web"
)

type fakeStreams struct{ applied, removed int }

func (f *fakeStreams) Apply(store.Camera) error { f.applied++; return nil }
func (f *fakeStreams) Remove(string) error      { f.removed++; return nil }

type client struct {
	t *testing.T
	*http.Client
	base string
}

func start(t *testing.T) (*client, *Server, *fakeStreams) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeStreams{}
	library, err := record.OpenLibrary(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, f, record.New(library, st), web.Files)
	s.probe = func(_ context.Context, address, user, pass string) (store.Info, error) {
		if pass != "secret" {
			return store.Info{}, media.ErrLogin
		}
		return store.Info{Video: "h264", Width: 1280, Height: 720}, nil
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return &client{t, &http.Client{Jar: jar}, ts.URL}, s, f
}

func (c *client) do(method, path string, body any, want int, headers ...string) map[string]any {
	c.t.Helper()
	b, _ := json.Marshal(body)
	r, _ := http.NewRequest(method, c.base+path, strings.NewReader(string(b)))
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	res, err := c.Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode != want {
		c.t.Fatalf("%s %s: got %d %v, want %d", method, path, res.StatusCode, out, want)
	}
	return out
}

type m = map[string]string

func TestLoginIsNeeded(t *testing.T) {
	c, _, _ := start(t)
	for _, x := range [][2]string{{"GET", "/api/cameras"}, {"POST", "/api/cameras"}, {"POST", "/api/test"}, {"PUT", "/api/prefs"}, {"GET", "/api/live/x/main"}, {"DELETE", "/api/cameras/x"}, {"PUT", "/api/order"}, {"POST", "/api/places"}, {"PUT", "/api/places/x"}, {"PUT", "/api/password"}, {"POST", "/api/users"}, {"PUT", "/api/users/x"}, {"DELETE", "/api/users/x"}, {"DELETE", "/api/places/x"}, {"GET", "/api/recording"}, {"PUT", "/api/recording"}, {"PUT", "/api/cameras/x/recording"}, {"GET", "/api/clips"}, {"GET", "/api/clips/x/1/video"}} {
		c.do(x[0], x[1], m{}, 401)
	}
	c.do("POST", "/api/setup", m{"name": "ana", "password": "short"}, 400)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	c.do("GET", "/api/cameras", nil, 200)
	c.do("POST", "/api/setup", m{"name": "eve", "password": "long enough"}, 409)
	c.do("POST", "/api/logout", m{}, 200, "Sec-Fetch-Site", "same-origin")
	c.do("GET", "/api/cameras", nil, 401)
	for range 10 {
		c.do("POST", "/api/login", m{"name": "ana", "password": "nope"}, 401)
	}
	c.do("POST", "/api/login", m{"name": "ana", "password": "long enough"}, 429)
}

func TestOtherSitesAreRefused(t *testing.T) {
	c, _, _ := start(t)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	r, _ := http.NewRequest("POST", c.base+"/api/logout", strings.NewReader("{}"))
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := c.Do(r)
	if err != nil || res.StatusCode != 403 {
		t.Fatalf("got %v %v", res.StatusCode, err)
	}
}

func TestCameraLife(t *testing.T) {
	c, _, f := start(t)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)

	cam := m{"name": "Door", "tz": "Europe/Sofia", "main": "rtsp://u:secret@10.0.0.5/stream1", "sub": "rtsp://10.0.0.5/stream2"}
	got := c.do("POST", "/api/cameras", cam, 200)
	id := got["id"].(string)
	if got["main"] != "rtsp://10.0.0.5/stream1" || got["user"] != "u" || got["hasPassword"] != true {
		t.Fatalf("got %v", got)
	}
	b, _ := json.Marshal(c.do("GET", "/api/cameras", nil, 200))
	if strings.Contains(string(b), "secret") {
		t.Fatal("the password reached the browser")
	}
	if f.applied != 1 {
		t.Fatalf("applied %d times", f.applied)
	}

	// Renaming keeps the password and doesn't interrupt the stream.
	edit := m{"name": "Front door", "tz": "Europe/Sofia", "main": "rtsp://10.0.0.5/stream1", "sub": "rtsp://10.0.0.5/stream2", "user": "u"}
	c.do("PUT", "/api/cameras/"+id, edit, 200)
	if f.applied != 1 {
		t.Fatal("renaming restarted the stream")
	}
	// Neither does changing its shape.
	edit["shape"], edit["fit"] = "16:9", "stretch"
	if got := c.do("PUT", "/api/cameras/"+id, edit, 200); got["shape"] != "16:9" || got["fit"] != "stretch" || f.applied != 1 {
		t.Fatalf("got %v, applied %d", got, f.applied)
	}
	edit["shape"] = "7:1"
	c.do("PUT", "/api/cameras/"+id, edit, 400)
	edit["shape"] = ""
	if got := c.do("PUT", "/api/cameras/"+id, edit, 200); got["shape"] != "" || got["fit"] != "" {
		t.Fatalf("got %v", got)
	}
	// The saved password is not sent to a new host, for either stream.
	edit["main"] = "rtsp://10.6.6.6/stream1"
	if e := c.do("PUT", "/api/cameras/"+id, edit, 400); e["error"] != "password_again" {
		t.Fatalf("got %v", e)
	}
	edit["main"], edit["sub"] = "rtsp://10.0.0.5/stream1", "rtsp://10.6.6.6/stream2"
	c.do("PUT", "/api/cameras/"+id, edit, 400)

	c.do("POST", "/api/cameras", m{"name": "x", "tz": "UTC", "main": "exec:reboot"}, 400)
	c.do("POST", "/api/cameras", m{"name": "x", "tz": "Nowhere/Land", "main": "rtsp://u:secret@h/"}, 400)
	if e := c.do("POST", "/api/test", m{"main": "rtsp://u:wrong@h/"}, 422); e["error"] != "login" {
		t.Fatalf("got %v", e)
	}
	c.do("GET", "/api/live/"+id+"/main", nil, 403, "Origin", "https://evil.example")
	c.do("DELETE", "/api/cameras/"+id, nil, 200)
	c.do("DELETE", "/api/cameras/"+id, nil, 404)
	if f.removed != 1 {
		t.Fatal("stream not removed")
	}
}

func TestInterfaceIsServed(t *testing.T) {
	c, _, _ := start(t)
	for _, p := range []string{"/", "/style.css", "/js/app.js", "/i18n/en.json", "/healthz"} {
		res, err := c.Get(c.base + p)
		if err != nil || res.StatusCode != 200 {
			t.Errorf("%s: %v %v", p, res.StatusCode, err)
		}
	}
}

func TestPlaces(t *testing.T) {
	c, _, f := start(t)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	places := func() []any { return c.do("GET", "/api/cameras", nil, 200)["places"].([]any) }

	// A camera that fails its test must not leave its new place behind.
	cam := m{"name": "Door", "newPlace": "Home", "tz": "Europe/Madrid", "main": "rtsp://u:wrong@10.0.0.5/1"}
	c.do("POST", "/api/cameras", cam, 422)
	if n := len(places()); n != 0 {
		t.Fatalf("%d places left behind", n)
	}
	cam["main"] = "rtsp://u:secret@10.0.0.5/1"
	got := c.do("POST", "/api/cameras", cam, 200)
	id, place := got["id"].(string), got["placeId"].(string)
	if place == "" || got["tz"] != "Europe/Madrid" {
		t.Fatalf("got %v", got)
	}
	c.do("POST", "/api/cameras", cam, 409) // the place exists now

	c.do("PUT", "/api/places/"+place, m{"name": "House", "tz": "Europe/Sofia"}, 200)
	c.do("PUT", "/api/places/"+place, m{"name": "House", "tz": "Nowhere/Land"}, 400)
	c.do("PUT", "/api/places/"+place, m{"name": " ", "tz": "UTC"}, 400)
	c.do("PUT", "/api/places/nope", m{"name": "X", "tz": "UTC"}, 404)
	c.do("POST", "/api/places", m{"name": "house", "tz": "UTC"}, 409)
	c.do("POST", "/api/cameras", m{"name": "x", "placeId": "nope", "main": "rtsp://u:secret@10.0.0.5/1"}, 404)

	got = c.do("PUT", "/api/cameras/"+id, m{"name": "Door", "placeId": place, "tz": "UTC", "main": "rtsp://10.0.0.5/1", "user": "u"}, 200)
	if got["tz"] != "Europe/Sofia" || f.applied != 1 {
		t.Fatalf("got %v, applied %d", got, f.applied)
	}
	c.do("PUT", "/api/order", map[string][]string{"cameras": {id}}, 200)
	c.do("PUT", "/api/order", map[string][]string{"cameras": {}}, 409)
	c.do("DELETE", "/api/places/"+place, nil, 200)
	c.do("DELETE", "/api/places/"+place, nil, 404)
}

func TestUsersSeeOnlyTheirPlaces(t *testing.T) {
	ana, s, _ := start(t)
	ana.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	add := func(name, place string) (id, placeID string) {
		c := ana.do("POST", "/api/cameras", m{"name": name, "newPlace": place, "tz": "UTC", "main": "rtsp://u:secret@10.0.0.5/1"}, 200)
		return c["id"].(string), c["placeId"].(string)
	}
	home, homePlace := add("Home cam", "Home")
	away, awayPlace := add("Away cam", "Away")
	loose, _ := add("Loose cam", "")

	type form = map[string]any
	ana.do("POST", "/api/users", form{"name": "bob", "password": "short", "lang": "es"}, 400)
	ana.do("POST", "/api/users", form{"name": "bob", "password": "bobs password", "lang": "es", "limited": true}, 400)
	ana.do("POST", "/api/users", form{"name": "Ana", "password": "bobs password", "lang": "es"}, 409)
	made := ana.do("POST", "/api/users", form{"name": "bob", "password": "bobs password", "lang": "es", "limited": true, "places": []string{homePlace}}, 200)
	bobID := made["id"].(string)

	jar, _ := cookiejar.New(nil)
	bob := &client{t, &http.Client{Jar: jar}, ana.base}
	bob.do("POST", "/api/login", m{"name": "bob", "password": "bobs password"}, 200)
	got := bob.do("GET", "/api/cameras", nil, 200)
	b, _ := json.Marshal(got)
	if len(got["cameras"].([]any)) != 1 || len(got["places"].([]any)) != 1 || got["users"] != nil || strings.Contains(string(b), "Away") || strings.Contains(string(b), "rtsp") {
		t.Fatalf("bob sees %s", b)
	}
	if b, _ := json.Marshal(ana.do("GET", "/api/cameras", nil, 200)); strings.Contains(strings.ToLower(string(b)), "hash") || strings.Contains(string(b), "salt") {
		t.Fatal("password data reached the browser")
	}

	// Asking directly doesn't help.
	for _, id := range []string{away, loose, "nope"} {
		bob.do("GET", "/api/live/"+id+"/main", nil, 404)
	}
	for _, x := range [][2]string{{"POST", "/api/users"}, {"PUT", "/api/users/" + bobID}, {"DELETE", "/api/users/" + bobID}, {"POST", "/api/cameras"}, {"PUT", "/api/cameras/" + home}, {"DELETE", "/api/cameras/" + home}, {"POST", "/api/test"}, {"PUT", "/api/order"}, {"POST", "/api/places"}, {"DELETE", "/api/places/" + homePlace}} {
		bob.do(x[0], x[1], form{"admin": true}, 403)
	}

	// Losing access ends the video that is already playing.
	s.live = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	watching := func() chan bool {
		res, err := bob.Get(bob.base + "/api/live/" + home + "/main")
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("bob can't watch: %v %v", res, err)
		}
		done := make(chan bool)
		go func() {
			res.Body.Read(make([]byte, 1))
			res.Body.Close()
			close(done)
		}()
		return done
	}
	ends := func(what string, done chan bool) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("still watching after %s", what)
		}
	}
	done := watching()
	ana.do("PUT", "/api/users/"+bobID, form{"name": "bob", "lang": "es", "limited": true, "places": []string{homePlace, awayPlace}}, 200)
	select {
	case <-done:
		t.Fatal("video stopped although bob may still watch")
	case <-time.After(200 * time.Millisecond):
	}
	ana.do("PUT", "/api/users/"+bobID, form{"name": "bob", "lang": "es", "limited": true, "places": []string{awayPlace}}, 200)
	ends("losing the place", done)
	ana.do("PUT", "/api/users/"+bobID, form{"name": "bob", "lang": "es"}, 200)
	done = watching()

	bob.do("PUT", "/api/password", m{"old": "wrong", "password": "another one"}, 400)
	bob.do("PUT", "/api/password", m{"old": "bobs password", "password": "another one"}, 200)
	bob.do("GET", "/api/cameras", nil, 200)
	me := ana.do("GET", "/api/cameras", nil, 200)["users"].([]any)[0].(map[string]any)["id"].(string)
	ana.do("DELETE", "/api/users/"+me, nil, 409)
	ana.do("DELETE", "/api/users/"+bobID, nil, 200)
	ends("being removed", done)
	bob.do("GET", "/api/cameras", nil, 401)
}
