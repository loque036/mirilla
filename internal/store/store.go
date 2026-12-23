// Package store keeps users, sessions and cameras in one small JSON file.
package store

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	hashRounds  = 600_000
	SessionLife = 90 * 24 * time.Hour
)

var (
	ErrNotFound  = errors.New("not_found")
	ErrSetupDone = errors.New("setup_done")
)

// Camera is one camera. Addresses never contain the login; it is kept apart so
// that it can be left out of everything sent to a browser.
type Camera struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Place  string `json:"place,omitempty"`
	TZ     string `json:"tz"`
	Main   string `json:"main"`
	Sub    string `json:"sub,omitempty"`
	User   string `json:"user,omitempty"`
	Pass   string `json:"pass,omitempty"`
	Info   Info   `json:"info"`
	SubInf Info   `json:"subInfo"`
}

// Info is what the connection test found out about a stream.
type Info struct {
	Video  string `json:"video,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Audio  string `json:"audio,omitempty"`
	// Silent cameras announce sound but never send any, which would leave
	// browsers waiting forever. Their sound track is dropped.
	Silent bool `json:"silent,omitempty"`
}

type User struct {
	Name  string          `json:"name"`
	Salt  string          `json:"salt"`
	Hash  string          `json:"hash"`
	Admin bool            `json:"admin"`
	Prefs json.RawMessage `json:"prefs,omitempty"`
}

type session struct {
	User    string    `json:"user"`
	Expires time.Time `json:"expires"`
}

type data struct {
	Users    []User             `json:"users"`
	Sessions map[string]session `json:"sessions"` // keyed by the hash of the token
	Cameras  []Camera           `json:"cameras"`
}

type Store struct {
	mu   sync.Mutex
	path string
	d    data
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "mirilla.json")}
	b, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &s.d); err != nil {
			return nil, err
		}
	}
	if s.d.Sessions == nil {
		s.d.Sessions = map[string]session{}
	}
	return s, nil
}

// save writes a new file and swaps it in, so a power cut never leaves half a file.
func (s *Store) save() error {
	b, err := json.MarshalIndent(s.d, "", " ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(s.path+".new", s.path)
}

func random(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

func hash(password, salt string) string {
	k, err := pbkdf2.Key(sha256.New, password, []byte(salt), hashRounds, 32)
	if err != nil {
		panic(err) // only for impossible key sizes
	}
	return hex.EncodeToString(k)
}

func tokenKey(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *Store) NeedsSetup() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.d.Users) == 0
}

// Setup creates the first user. It works only while there are none.
func (s *Store) Setup(name, password string) error {
	salt := random(16)
	h := hash(password, salt)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.d.Users) > 0 {
		return ErrSetupDone
	}
	s.d.Users = []User{{Name: name, Salt: salt, Hash: h, Admin: true}}
	return s.save()
}

// Login checks a password and returns a new session token.
func (s *Store) Login(name, password string) (string, bool, error) {
	s.mu.Lock()
	u := User{Salt: "unknown user", Hash: strings.Repeat("0", 64)}
	i := slices.IndexFunc(s.d.Users, func(u User) bool { return strings.EqualFold(u.Name, name) })
	if i >= 0 {
		u = s.d.Users[i]
	}
	s.mu.Unlock()

	// Unknown names take as long as wrong passwords.
	ok := subtle.ConstantTimeCompare([]byte(hash(password, u.Salt)), []byte(u.Hash)) == 1
	if !ok || i < 0 {
		return "", false, nil
	}

	token := random(32)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.d.Sessions {
		if now.After(v.Expires) {
			delete(s.d.Sessions, k)
		}
	}
	s.d.Sessions[tokenKey(token)] = session{User: u.Name, Expires: now.Add(SessionLife)}
	return token, true, s.save()
}

func (s *Store) Logout(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.d.Sessions, tokenKey(token))
	return s.save()
}

// Session returns the user a token belongs to.
func (s *Store) Session(token string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, ok := s.d.Sessions[tokenKey(token)]
	if !ok || time.Now().After(ses.Expires) {
		return User{}, false
	}
	for _, u := range s.d.Users {
		if u.Name == ses.User {
			return u, true
		}
	}
	return User{}, false
}

func (s *Store) SetPrefs(name string, prefs json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.d.Users {
		if s.d.Users[i].Name == name {
			s.d.Users[i].Prefs = prefs
			return s.save()
		}
	}
	return ErrNotFound
}

func (s *Store) Cameras() []Camera {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.d.Cameras)
}

func (s *Store) Camera(id string) (Camera, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.d.Cameras {
		if c.ID == id {
			return c, true
		}
	}
	return Camera{}, false
}

// SaveCamera adds a camera without an ID, or replaces the one with the same ID.
func (s *Store) SaveCamera(c Camera) (Camera, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = "cam_" + random(6)
		s.d.Cameras = append(s.d.Cameras, c)
		return c, s.save()
	}
	for i := range s.d.Cameras {
		if s.d.Cameras[i].ID == c.ID {
			s.d.Cameras[i] = c
			return c, s.save()
		}
	}
	return c, ErrNotFound
}

func (s *Store) DeleteCamera(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.d.Cameras)
	s.d.Cameras = slices.DeleteFunc(s.d.Cameras, func(c Camera) bool { return c.ID == id })
	if len(s.d.Cameras) == n {
		return ErrNotFound
	}
	return s.save()
}
