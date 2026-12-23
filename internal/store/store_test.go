package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUsersAndSessions(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !s.NeedsSetup() {
		t.Fatal("a new store should need setup")
	}
	if err := s.Setup("Ana", "correct horse"); err != nil {
		t.Fatal(err)
	}
	if err := s.Setup("Eve", "another one"); err != ErrSetupDone {
		t.Fatalf("second setup: got %v", err)
	}
	if _, ok, _ := s.Login("ana", "wrong"); ok {
		t.Fatal("wrong password accepted")
	}
	if _, ok, _ := s.Login("nobody", "correct horse"); ok {
		t.Fatal("unknown user accepted")
	}
	token, ok, err := s.Login("ana", "correct horse")
	if err != nil || !ok {
		t.Fatalf("login failed: %v", err)
	}

	// Everything must survive a restart.
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	if u, ok := s.Session(token); !ok || u.Name != "Ana" {
		t.Fatal("session lost after reopening")
	}
	if err := s.Logout(token); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Session(token); ok {
		t.Fatal("session still valid after logout")
	}
}

func TestCameras(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.SaveCamera(Camera{Name: "Door"})
	if err != nil || c.ID == "" {
		t.Fatalf("save: %v %q", err, c.ID)
	}
	c.Name = "Front door"
	if _, err := s.SaveCamera(c); err != nil {
		t.Fatal(err)
	}
	if got := s.Cameras(); len(got) != 1 || got[0].Name != "Front door" {
		t.Fatalf("got %+v", got)
	}
	if err := s.DeleteCamera(c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCamera(c.ID); err != ErrNotFound {
		t.Fatalf("got %v", err)
	}
}

func TestOldPlacesAreConverted(t *testing.T) {
	dir := t.TempDir()
	old := `{"cameras":[
		{"id":"a","name":"A","place":"Spain","tz":"UTC"},
		{"id":"b","name":"B","place":"Spain","tz":"Europe/Madrid"},
		{"id":"c","name":"C","place":"spain","tz":"Europe/Madrid"},
		{"id":"d","name":"D","place":"Spain","tz":"Europe/Madrid"},
		{"id":"e","name":"E","tz":"Asia/Tokyo"}]}`
	if err := os.WriteFile(filepath.Join(dir, "mirilla.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time there is nothing left to convert
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		p := s.Places()
		if len(p) != 1 || p[0].Name != "Spain" || p[0].TZ != "Europe/Madrid" {
			t.Fatalf("places: %+v", p)
		}
		for _, c := range s.Cameras() {
			if c.ID == "e" {
				if c.PlaceID != "" || c.TZ != "Asia/Tokyo" {
					t.Fatalf("camera without a place changed: %+v", c)
				}
			} else if c.PlaceID != p[0].ID || c.TZ != "Europe/Madrid" || c.OldPlace != "" {
				t.Fatalf("camera: %+v", c)
			}
		}
	}
}

func TestPlacesAndOrder(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.SavePlace(Place{Name: "Home", TZ: "Europe/Madrid"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePlace(Place{Name: "home", TZ: "UTC"}); err != ErrNameTaken {
		t.Fatalf("same name: %v", err)
	}
	a, _ := s.SaveCamera(Camera{Name: "A", PlaceID: p.ID, TZ: "UTC"})
	b, _ := s.SaveCamera(Camera{Name: "B", TZ: "UTC"})
	if a.TZ != "Europe/Madrid" {
		t.Fatalf("the camera should follow its place, got %s", a.TZ)
	}
	p.Name, p.TZ = "HOME", "Europe/Sofia"
	if _, err := s.SavePlace(p); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Camera(a.ID); c.TZ != "Europe/Sofia" {
		t.Fatalf("place moved, camera stayed at %s", c.TZ)
	}
	if err := s.DeletePlace(p.ID); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Camera(a.ID); c.PlaceID != "" || c.TZ != "Europe/Sofia" {
		t.Fatalf("after removing the place: %+v", c)
	}
	if _, err := s.SaveCamera(Camera{Name: "C", PlaceID: p.ID}); err != ErrNotFound {
		t.Fatalf("unknown place: %v", err)
	}

	for _, bad := range [][]string{{a.ID}, {a.ID, a.ID}, {a.ID, "x"}, {a.ID, b.ID, "x"}} {
		if err := s.OrderCameras(bad); err != ErrOrder {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if err := s.OrderCameras([]string{b.ID, a.ID}); err != nil {
		t.Fatal(err)
	}
	if c := s.Cameras(); len(c) != 2 || c[0].ID != b.ID {
		t.Fatalf("order: %+v", c)
	}
}
