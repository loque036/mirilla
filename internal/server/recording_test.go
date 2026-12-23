package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/record"
)

func TestRecordingSettings(t *testing.T) {
	c, s, _ := start(t)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	form := m{"name": "Door", "tz": "Europe/Madrid", "main": "rtsp://10.0.0.5/a", "password": "secret"}
	id := c.do("POST", "/api/cameras", form, 200)["id"].(string)

	if cam, _ := s.store.Camera(id); cam.Record || cam.Sensitivity != 6 {
		t.Errorf("a new camera: %+v", cam)
	}
	c.do("PUT", "/api/cameras/"+id+"/recording", map[string]any{"record": true, "sensitivity": 11}, 400)
	c.do("PUT", "/api/cameras/nope/recording", map[string]any{"record": true, "sensitivity": 5}, 404)
	c.do("PUT", "/api/cameras/"+id+"/recording", map[string]any{"record": true, "always": true, "sensitivity": 8}, 200)
	form["name"] = "Front door"
	c.do("PUT", "/api/cameras/"+id, form, 200)
	if cam, _ := s.store.Camera(id); !cam.Record || !cam.Always || cam.Sensitivity != 8 || cam.Name != "Front door" {
		t.Errorf("changing the camera lost its recording settings: %+v", cam)
	}

	for _, bad := range []string{"xy", "ff", strings.Repeat("f", 146)} {
		c.do("PUT", "/api/cameras/"+id+"/mask", m{"mask": bad}, 400)
	}
	mask := "80" + strings.Repeat("0", 142)
	c.do("PUT", "/api/cameras/nope/mask", m{"mask": mask}, 404)
	c.do("PUT", "/api/cameras/"+id+"/mask", m{"mask": mask}, 200)
	c.do("PUT", "/api/cameras/"+id, form, 200)
	if cam, _ := s.store.Camera(id); string(cam.Mask) != mask || !cam.Mask.Covers(0) || cam.Mask.Covers(1) {
		t.Errorf("mask: %q", cam.Mask)
	}
	c.do("PUT", "/api/cameras/"+id+"/mask", m{"mask": strings.Repeat("0", 144)}, 200)
	if cam, _ := s.store.Camera(id); cam.Mask != "" {
		t.Errorf("a mask that covers nothing: %q", cam.Mask)
	}

	now := c.do("GET", "/api/recording", nil, 200)["settings"].(map[string]any)
	if now["days"] != 14.0 || now["before"] != 5.0 || now["after"] != 10.0 || now["minutes"] != 5.0 {
		t.Errorf("defaults: %v", now)
	}
	for _, bad := range []map[string]int{{"days": 0, "before": 5, "after": 10, "minutes": 5}, {"days": 9999, "before": 5, "after": 10, "minutes": 5}, {"days": 7, "before": 0, "after": 10, "minutes": 5}, {"days": 7, "before": 5, "after": 1, "minutes": 5}, {"days": 7, "before": 5, "after": 10}, {"days": 7, "before": 5, "after": 10, "minutes": 61}} {
		c.do("PUT", "/api/recording", bad, 400)
	}
	c.do("PUT", "/api/recording", map[string]int{"days": 7, "before": 3, "after": 20, "minutes": 5}, 200)
	if r := s.store.Recording(); r.Days != 7 || r.Before != 3 || r.After != 20 {
		t.Errorf("saved: %+v", r)
	}
}

func TestWhoMaySeeRecordings(t *testing.T) {
	c, _, _ := start(t)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	form := m{"name": "Door", "tz": "Europe/Madrid", "main": "rtsp://10.0.0.5/a", "password": "secret", "newPlace": "Home"}
	cam := c.do("POST", "/api/cameras", form, 200)
	form["name"], form["newPlace"] = "Hall", "Office"
	c.do("POST", "/api/cameras", form, 200)
	c.do("GET", "/api/clips?day=2026-12-23&zone=UTC", nil, 200)
	c.do("GET", "/api/clips?day=yesterday&zone=UTC", nil, 400)
	c.do("GET", "/api/clips/"+cam["id"].(string)+"/5/video", nil, 404)
	c.do("GET", "/api/clips/"+cam["id"].(string)+"/..%2f..%2fx/video", nil, 404)

	guest := map[string]any{"name": "bob", "password": "long enough", "lang": "auto", "limited": true, "places": []any{cam["placeId"]}}
	id := c.do("POST", "/api/users", guest, 200)["id"].(string)
	as := func(name string) {
		c.do("POST", "/api/login", m{"name": name, "password": "long enough"}, 200)
	}
	as("bob")
	if u := c.do("GET", "/api/state", nil, 200)["user"].(map[string]any); u["recordings"] != false {
		t.Error("recordings are allowed without asking")
	}
	c.do("GET", "/api/clips?day=2026-12-23&zone=UTC", nil, 403)
	c.do("GET", "/api/recording", nil, 403)
	c.do("PUT", "/api/recording", m{}, 403)
	c.do("PUT", "/api/cameras/"+cam["id"].(string)+"/recording", m{}, 403)

	as("ana")
	guest["recordings"], guest["password"] = true, ""
	c.do("PUT", "/api/users/"+id, guest, 200)
	as("bob")
	c.do("GET", "/api/clips?day=2026-12-23&zone=UTC", nil, 200)
	c.do("GET", "/api/recording", nil, 403)
}

func TestClipsOfOtherPlacesStayHidden(t *testing.T) {
	c, s, _ := start(t)
	c.do("POST", "/api/setup", m{"name": "ana", "password": "long enough"}, 200)
	add := func(name, place, tz string) (string, string) {
		x := c.do("POST", "/api/cameras", m{"name": name, "tz": tz, "main": "rtsp://10.0.0.5/a", "password": "secret", "newPlace": place}, 200)
		return x["id"].(string), x["placeId"].(string)
	}
	door, home := add("Door", "Home", "Europe/Sofia")
	hall, _ := add("Hall", "Office", "Europe/Madrid")
	// Half past midnight in Sofia is still the day before in Madrid.
	at := time.Date(2026, 12, 23, 22, 30, 0, 0, time.UTC).UnixMilli()
	sofia, _ := time.LoadLocation("Europe/Sofia")
	for _, id := range []string{door, hall} {
		if err := s.rec.Library.Add(record.Clip{Camera: id, Start: at, Length: 9000}, "Front Door", sofia, []byte("0123456789"), []byte("jpg")); err != nil {
			t.Fatal(err)
		}
	}
	list := func(day, zone string) []string {
		out := []string{}
		for _, x := range c.do("GET", "/api/clips?day="+day+"&zone="+zone, nil, 200)["clips"].([]any) {
			out = append(out, x.(map[string]any)["camera"].(string))
		}
		return out
	}
	if a, b := list("2026-12-23", "Europe/Madrid"), list("2026-12-23", "Europe/Sofia"); len(a) != 2 || len(b) != 0 {
		t.Errorf("days: %v %v", a, b)
	}
	c.do("POST", "/api/users", map[string]any{"name": "bob", "password": "long enough", "lang": "auto", "limited": true, "places": []string{home}, "recordings": true}, 200)
	c.do("POST", "/api/login", m{"name": "bob", "password": "long enough"}, 200)
	if a := list("2026-12-24", "Europe/Sofia"); len(a) != 1 || a[0] != door {
		t.Errorf("limited user: %v", a)
	}
	url := func(id, what string) string { return fmt.Sprintf("/api/clips/%s/%d/%s", id, at, what) }
	c.do("GET", url(hall, "video"), nil, 404)
	c.do("GET", url(hall, "picture"), nil, 404)
	c.do("GET", url(door, "else"), nil, 404)
	cut := func(id, clock string, to int64) map[string]any {
		return map[string]any{"camera": id, "clock": clock, "from": at, "to": to}
	}
	c.do("POST", "/api/exports", cut(hall, "left", at+5000), 404)
	c.do("POST", "/api/exports", cut(door, "middle", at+5000), 400)
	c.do("POST", "/api/exports", cut(door, "left", at), 400)
	c.do("GET", "/api/exports/nope", nil, 404)
	c.do("GET", "/api/exports/nope/file", nil, 404)
	c.do("GET", url(door, "picture?at=x"), nil, 400)
	c.do("GET", url(hall, "picture?at=1"), nil, 404)

	r, _ := http.NewRequest("GET", c.base+url(door, "download"), nil)
	r.Header.Set("Range", "bytes=2-4")
	res, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if name := res.Header.Get("Content-Disposition"); res.StatusCode != 206 || string(b) != "234" || !strings.Contains(name, "front_door-20261224_003000.mp4") {
		t.Errorf("download: %d %q %q", res.StatusCode, b, name)
	}
}
