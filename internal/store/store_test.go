package store

import "testing"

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
