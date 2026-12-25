package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/store"
)

func TestHome(t *testing.T) {
	c, s, _ := start(t)
	c.do("GET", "/api/home", nil, 401)
	c.do("POST", "/api/keys", m{"name": "Home Assistant"}, 401)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	c.do("GET", "/api/home", nil, 401) // logging in is something else
	c.do("POST", "/api/keys", m{"name": " "}, 400)
	made := c.do("POST", "/api/keys", m{"name": "Home Assistant"}, 200)
	door, _ := s.store.SaveCamera(store.Camera{Name: "Door", TZ: "UTC", Main: "rtsp://192.0.2.7/1", User: "u", Pass: "hidden", Doorbell: "192.0.2.7"})
	other, _ := s.store.SaveCamera(store.Camera{Name: "Office", TZ: "UTC", Main: "rtsp://192.0.2.8/1"})
	with := []string{"Authorization", "Bearer " + made["key"].(string)}

	// The key is shown once and never again.
	list, _ := json.Marshal(c.do("GET", "/api/cameras", nil, 200))
	if !strings.Contains(string(list), made["id"].(string)) || strings.Contains(string(list), made["key"].(string)) {
		t.Error("the list of keys:", string(list))
	}

	// Without the session, the key opens only what is meant for it.
	plain := &client{t, &http.Client{}, c.base}
	home := plain.do("GET", "/api/home", nil, 200, with...)
	cams := home["cameras"].([]any)
	first := cams[0].(map[string]any)
	if len(cams) != 2 || first["name"] != "Door" || first["doorbell"] != true || first["record"] != false || home["id"] == "" {
		t.Error(home)
	}
	if b, _ := json.Marshal(home); strings.Contains(string(b), "hidden") || strings.Contains(string(b), "192.0.2") {
		t.Error("it tells too much:", string(b))
	}
	plain.do("GET", "/api/cameras", nil, 401, with...)
	plain.do("GET", "/api/recording", nil, 401, with...)
	plain.do("GET", "/api/clips?day=2026-01-01&zone=UTC", nil, 401, with...)
	plain.do("DELETE", "/api/keys/"+made["id"].(string), nil, 401, with...)
	plain.do("GET", "/api/home", nil, 401, "Authorization", "Bearer mirilla_wrong")
	plain.do("GET", "/api/home", nil, 401, "Authorization", "Bearer ")

	// Recording.
	plain.do("PUT", "/api/home/"+door.ID+"/recording", map[string]bool{"record": true}, 200, with...)
	if x, _ := s.store.Camera(door.ID); !x.Record || x.Sensitivity == 0 {
		t.Error("recording is not on", x)
	}
	plain.do("PUT", "/api/home/"+door.ID+"/recording", m{}, 400, with...)
	plain.do("PUT", "/api/home/nothing/recording", map[string]bool{"record": true}, 404, with...)
	plain.do("PUT", "/api/home/"+door.ID+"/recording", map[string]bool{"record": true}, 401)

	// What happens.
	r, _ := http.NewRequestWithContext(t.Context(), "GET", c.base+"/api/home/events", nil)
	r.Header.Set(with[0], with[1])
	res, err := http.DefaultClient.Do(r)
	if err != nil || res.StatusCode != 200 {
		t.Fatal(res, err)
	}
	defer res.Body.Close()
	lines := make(chan string, 16)
	go func() {
		for in := bufio.NewScanner(res.Body); in.Scan(); {
			if x, ok := strings.CutPrefix(in.Text(), "data: "); ok {
				lines <- x
			}
		}
	}()
	next := func(want string) {
		t.Helper()
		select {
		case x := <-lines:
			if !strings.Contains(x, want) {
				t.Errorf("got %s, want %s", x, want)
			}
		case <-time.After(5 * time.Second):
			t.Error("nothing came, want", want)
		}
	}
	next(`"type":"home"`)
	plain.do("PUT", "/api/home/"+door.ID+"/recording", map[string]bool{"record": false}, 200, with...)
	next(`"record":false`)
	s.store.RecordCamera(door.ID, true, true, 6)
	next(`"always":true`)
	for _, on := range []bool{false, true} {
		plain.do("PUT", "/api/home/"+door.ID+"/recording", map[string]bool{"record": on}, 200, with...)
		next(`"record":` + map[bool]string{true: "true", false: "false"}[on])
	}
	if x, _ := s.store.Camera(door.ID); !x.Record || !x.Always {
		t.Error("switching forgot that it always records")
	}
	s.Rang(netip.MustParseAddr("192.0.2.7"))
	next(`"type":"ring"`)

	// Live video, for as long as the key exists.
	s.play = func(_ context.Context, c store.Camera, to io.Writer) error {
		_, err := io.WriteString(to, "video of "+c.Name)
		return err
	}
	video := first["video"].(string)
	get := func(path string) (int, string) {
		res, err := http.Get(c.base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, text := get(video); code != 200 || text != "video of Door" {
		t.Error(code, text)
	}
	if code, _ := get(strings.Replace(video, door.ID, other.ID, 1)); code != 401 {
		t.Error("a ticket opened another camera", code)
	}
	if code, _ := get("/api/home/" + door.ID + "/video"); code != 401 {
		t.Error("no ticket needed", code)
	}
	c.do("DELETE", "/api/keys/"+made["id"].(string), nil, 200)
	c.do("DELETE", "/api/keys/"+made["id"].(string), nil, 404)
	plain.do("GET", "/api/home", nil, 401, with...)
	if code, _ := get(video); code != 401 {
		t.Error("the key is gone, but not its ticket", code)
	}
}
