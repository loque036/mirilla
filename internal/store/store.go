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
	ErrNameTaken = errors.New("name_taken")
	ErrOrder     = errors.New("order_changed")
	ErrUserTaken = errors.New("user_taken")
	ErrLastAdmin = errors.New("last_admin")
)

// Camera is one camera. Addresses never contain the login; it is kept apart so
// that it can be left out of everything sent to a browser.
type Camera struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// PlaceID is empty for a camera without a place. TZ always holds the time
	// zone to show; for a camera in a place it follows the place.
	PlaceID string `json:"placeId,omitempty"`
	TZ      string `json:"tz"`
	// OldPlace is the place's name, as saved before places had settings.
	OldPlace string `json:"place,omitempty"`
	Main     string `json:"main"`
	Sub      string `json:"sub,omitempty"`
	User     string `json:"user,omitempty"`
	Pass     string `json:"pass,omitempty"`
	Info     Info   `json:"info"`
	SubInf   Info   `json:"subInfo"`
	// Shape is how the picture is shown: "16:9", "4:3", or empty for its own.
	// Fit says how to get it into another shape: whole, crop or stretch.
	Shape string `json:"shape,omitempty"`
	Fit   string `json:"fit,omitempty"`
	// Record saves video when something moves, with Always also when nothing
	// does. Sensitivity goes from 1 to 10.
	Record      bool `json:"record,omitempty"`
	Always      bool `json:"always,omitempty"`
	Sensitivity int  `json:"sensitivity"`
	// Mask marks the parts of the picture where movement doesn't count.
	Mask Mask `json:"mask,omitempty"`
	// Doorbell is the address a Tapo doorbell rings from. Empty for other cameras.
	Doorbell string `json:"doorbell,omitempty"`
	// Talk is what the doorbell knows of the Tapo password, see talk.Secret.
	Talk string `json:"talk,omitempty"`
}

// CanTalk tells whether there is a speaker to talk through.
func (c Camera) CanTalk() bool { return c.Doorbell != "" && c.Talk != "" }

// Mask divides a picture into MaskColumns by MaskRows cells and holds one bit
// for each, row by row, as hexadecimal text. Empty means that everything counts.
type Mask string

const (
	MaskColumns = 32
	MaskRows    = 18
)

// ParseMask checks a mask. One that covers nothing becomes empty.
func ParseMask(s string) (Mask, bool) {
	b, err := hex.DecodeString(s)
	if err != nil || (len(b) != 0 && len(b) != MaskColumns*MaskRows/8) {
		return "", false
	}
	if strings.Trim(s, "0") == "" {
		return "", true
	}
	return Mask(strings.ToLower(s)), true
}

// NewMask makes a mask of the cells for which covered is true.
func NewMask(covered func(cell int) bool) Mask {
	b := make([]byte, MaskColumns*MaskRows/8)
	for i := range MaskColumns * MaskRows {
		if covered(i) {
			b[i/8] |= 0x80 >> (i % 8)
		}
	}
	m, _ := ParseMask(hex.EncodeToString(b))
	return m
}

// Covers tells whether a cell is covered.
func (m Mask) Covers(cell int) bool {
	b, err := hex.DecodeString(string(m))
	return err == nil && cell/8 < len(b) && b[cell/8]&(0x80>>(cell%8)) != 0
}

// DefaultSensitivity notices a person without minding leaves and rain too much.
const DefaultSensitivity = 6

// Recording says how long to keep recordings, and how many seconds to save
// before and after movement. No file gets longer than Minutes. Size is
// "original", or how small videos are made.
type Recording struct {
	Days    int    `json:"days"`
	Before  int    `json:"before"`
	After   int    `json:"after"`
	Minutes int    `json:"minutes"`
	Size    string `json:"size"`
}

var defaultRecording = Recording{Days: 14, Before: 5, After: 10, Minutes: 5, Size: "original"}

// Place groups cameras, usually a house, and sets the time on their clocks.
type Place struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	TZ   string `json:"tz"`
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
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Salt  string          `json:"salt"`
	Hash  string          `json:"hash"`
	Admin bool            `json:"admin"`
	Prefs json.RawMessage `json:"prefs,omitempty"`
	// Limited users only see cameras in Places. Admins see everything.
	Limited bool     `json:"limited,omitempty"`
	Places  []string `json:"places,omitempty"`
	// Recordings lets a user watch what was recorded, not only live video.
	Recordings bool `json:"recordings,omitempty"`
}

// MaySeeRecordings tells whether a user may watch recordings of the cameras
// they can see.
func (u User) MaySeeRecordings() bool { return u.Admin || u.Recordings }

// MaySee tells whether a user may watch a camera. A limited user never sees a
// camera without a place.
func (u User) MaySee(c Camera) bool {
	return u.Admin || !u.Limited || (c.PlaceID != "" && slices.Contains(u.Places, c.PlaceID))
}

// Lang is the language chosen for a user, "auto" when it follows the device.
func (u User) Lang() string {
	var p struct{ Lang string }
	if json.Unmarshal(u.Prefs, &p) != nil || p.Lang == "" {
		return "auto"
	}
	return p.Lang
}

func (u *User) setLang(lang string) error {
	p := map[string]any{}
	if len(u.Prefs) > 0 {
		if err := json.Unmarshal(u.Prefs, &p); err != nil || p == nil {
			p = map[string]any{}
		}
	}
	p["lang"] = lang
	b, err := json.Marshal(p)
	u.Prefs = b
	return err
}

type session struct {
	User    string    `json:"user"`
	Expires time.Time `json:"expires"`
}

type data struct {
	Users    []User             `json:"users"`
	Sessions map[string]session `json:"sessions"` // keyed by the hash of the token
	Cameras  []Camera           `json:"cameras"`
	Places   []Place            `json:"places"`
	// Recording is empty until somebody changes it.
	Recording *Recording `json:"recording,omitempty"`
	// Home tells this Mirilla from others.
	Home string `json:"home,omitempty"`
	Keys []Key  `json:"keys,omitempty"`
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
	changed := s.convertPlaces()
	if s.d.Home == "" { // saved with the next change, or now if there already is a file
		s.d.Home = random(8)
		changed = changed || b != nil
	}
	for i := range s.d.Cameras {
		if s.d.Cameras[i].Sensitivity == 0 {
			s.d.Cameras[i].Sensitivity = DefaultSensitivity
			changed = true
		}
	}
	for i := range s.d.Users {
		if s.d.Users[i].ID == "" {
			s.d.Users[i].ID = "user_" + random(6)
			changed = true
		}
	}
	if changed {
		if err := s.save(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// convertPlaces turns the place names older versions saved with each camera
// into places. A place gets the time zone most of its cameras had.
func (s *Store) convertPlaces() bool {
	votes := map[string]map[string]int{}
	for _, c := range s.d.Cameras {
		if c.OldPlace != "" {
			if votes[c.OldPlace] == nil {
				votes[c.OldPlace] = map[string]int{}
			}
			votes[c.OldPlace][c.TZ]++
		}
	}
	if len(votes) == 0 {
		return false
	}
	for i := range s.d.Cameras {
		c := &s.d.Cameras[i]
		if c.OldPlace == "" {
			continue
		}
		at := s.placeNamed(c.OldPlace)
		if at < 0 {
			tz := c.TZ
			for z, n := range votes[c.OldPlace] {
				if n > votes[c.OldPlace][tz] {
					tz = z
				}
			}
			at = len(s.d.Places)
			s.d.Places = append(s.d.Places, Place{ID: "place_" + random(6), Name: c.OldPlace, TZ: tz})
		}
		c.PlaceID, c.TZ, c.OldPlace = s.d.Places[at].ID, s.d.Places[at].TZ, ""
	}
	return true
}

func (s *Store) placeNamed(name string) int {
	return slices.IndexFunc(s.d.Places, func(p Place) bool { return strings.EqualFold(p.Name, name) })
}

func (s *Store) placeByID(id string) int {
	return slices.IndexFunc(s.d.Places, func(p Place) bool { return p.ID == id })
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
	s.d.Users = []User{{ID: "user_" + random(6), Name: name, Salt: salt, Hash: h, Admin: true}}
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
	// The user may have been changed or removed while the password was checked.
	if !slices.ContainsFunc(s.d.Users, func(x User) bool { return x.ID == u.ID && x.Name == u.Name && x.Hash == u.Hash }) {
		return "", false, nil
	}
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

// SaveCamera adds a camera without an ID, or replaces the one with the same ID,
// which keeps its recording settings.
func (s *Store) SaveCamera(c Camera) (Camera, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.PlaceID != "" {
		i := s.placeByID(c.PlaceID)
		if i < 0 {
			return c, ErrNotFound
		}
		c.TZ = s.d.Places[i].TZ
	}
	if c.ID == "" {
		c.ID = "cam_" + random(6)
		c.Record, c.Always, c.Sensitivity = false, false, DefaultSensitivity
		s.d.Cameras = append(s.d.Cameras, c)
		return c, s.save()
	}
	for i := range s.d.Cameras {
		if old := s.d.Cameras[i]; old.ID == c.ID {
			c.Record, c.Always, c.Sensitivity, c.Mask = old.Record, old.Always, old.Sensitivity, old.Mask
			s.d.Cameras[i] = c
			return c, s.save()
		}
	}
	return c, ErrNotFound
}

// RecordCamera changes when a camera records, and how easily it sees movement.
func (s *Store) RecordCamera(id string, record, always bool, sensitivity int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.d.Cameras {
		if c := &s.d.Cameras[i]; c.ID == id {
			c.Record, c.Always, c.Sensitivity = record, record && always, sensitivity
			return s.save()
		}
	}
	return ErrNotFound
}

// SwitchRecording turns recording off, and on again the way it was.
func (s *Store) SwitchRecording(id string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.d.Cameras {
		if s.d.Cameras[i].ID == id {
			s.d.Cameras[i].Record = on
			return s.save()
		}
	}
	return ErrNotFound
}

// MaskCamera changes where movement doesn't count.
func (s *Store) MaskCamera(id string, m Mask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.d.Cameras {
		if s.d.Cameras[i].ID == id {
			s.d.Cameras[i].Mask = m
			return s.save()
		}
	}
	return ErrNotFound
}

func (s *Store) Recording() Recording {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.d.Recording == nil {
		return defaultRecording
	}
	r := *s.d.Recording
	if r.Minutes == 0 { // saved before this could be chosen
		r.Minutes = defaultRecording.Minutes
	}
	if r.Size == "" {
		r.Size = defaultRecording.Size
	}
	return r
}

func (s *Store) SetRecording(r Recording) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Recording = &r
	return s.save()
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

// OrderCameras sorts the cameras. ids must name every camera exactly once.
func (s *Store) OrderCameras(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := map[string]Camera{}
	for _, c := range s.d.Cameras {
		at[c.ID] = c
	}
	if len(ids) != len(at) {
		return ErrOrder
	}
	sorted := make([]Camera, 0, len(ids))
	for _, id := range ids {
		c, ok := at[id]
		if !ok {
			return ErrOrder
		}
		delete(at, id)
		sorted = append(sorted, c)
	}
	s.d.Cameras = sorted
	return s.save()
}

func (s *Store) Places() []Place {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.d.Places)
}

// SavePlace adds a place without an ID, or changes the one with the same ID and
// the time zone of its cameras.
func (s *Store) SavePlace(p Place) (Place, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.placeNamed(p.Name); i >= 0 && s.d.Places[i].ID != p.ID {
		return p, ErrNameTaken
	}
	if p.ID == "" {
		p.ID = "place_" + random(6)
		s.d.Places = append(s.d.Places, p)
		return p, s.save()
	}
	i := s.placeByID(p.ID)
	if i < 0 {
		return p, ErrNotFound
	}
	s.d.Places[i] = p
	for j := range s.d.Cameras {
		if s.d.Cameras[j].PlaceID == p.ID {
			s.d.Cameras[j].TZ = p.TZ
		}
	}
	return p, s.save()
}

// DeletePlace removes a place. Its cameras stay and keep their time zone.
func (s *Store) DeletePlace(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.placeByID(id)
	if i < 0 {
		return ErrNotFound
	}
	s.d.Places = slices.Delete(s.d.Places, i, i+1)
	for j := range s.d.Cameras {
		if s.d.Cameras[j].PlaceID == id {
			s.d.Cameras[j].PlaceID = ""
		}
	}
	for j := range s.d.Users {
		u := &s.d.Users[j]
		u.Places = slices.DeleteFunc(slices.Clone(u.Places), func(p string) bool { return p == id })
	}
	return s.save()
}

func (s *Store) Users() []User {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.d.Users)
}

// UserForm is what an admin fills in about a user.
type UserForm struct {
	ID, Name, Password, Lang string
	Admin, Limited           bool
	Recordings               bool
	Places                   []string
}

// SaveUser adds a user without an ID, or changes the one with the same ID. An
// empty password keeps the current one. A new password ends the user's sessions,
// except the one keepToken belongs to.
func (s *Store) SaveUser(f UserForm, keepToken string) (User, error) {
	salt, hashed := "", ""
	if f.Password != "" {
		salt = random(16)
		hashed = hash(f.Password, salt)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.d.Users, func(u User) bool { return u.ID != f.ID && strings.EqualFold(u.Name, f.Name) }) {
		return User{}, ErrUserTaken
	}
	var u User
	i := -1
	if f.ID != "" {
		if i = s.userByID(f.ID); i < 0 {
			return User{}, ErrNotFound
		}
		u = s.d.Users[i]
		if u.Admin && !f.Admin && s.admins() == 1 {
			return User{}, ErrLastAdmin
		}
	} else {
		u.ID = "user_" + random(6)
	}
	oldName := u.Name
	u.Name, u.Admin, u.Limited, u.Places = f.Name, f.Admin, false, nil
	u.Recordings = f.Recordings || f.Admin
	if f.Limited && !f.Admin {
		u.Limited = true
		for _, id := range f.Places {
			if s.placeByID(id) >= 0 && !slices.Contains(u.Places, id) {
				u.Places = append(u.Places, id)
			}
		}
	}
	if err := u.setLang(f.Lang); err != nil {
		return User{}, err
	}
	if hashed != "" {
		u.Salt, u.Hash = salt, hashed
	}
	if i < 0 {
		s.d.Users = append(s.d.Users, u)
		return u, s.save()
	}
	s.d.Users[i] = u
	keep := tokenKey(keepToken)
	for k, v := range s.d.Sessions {
		if v.User != oldName {
			continue
		}
		if hashed != "" && k != keep {
			delete(s.d.Sessions, k)
			continue
		}
		v.User = u.Name
		s.d.Sessions[k] = v
	}
	return u, s.save()
}

// SetPassword changes a user's own password, if they know the current one, and
// ends their other sessions.
func (s *Store) SetPassword(id, old, password, keepToken string) (bool, error) {
	s.mu.Lock()
	i := s.userByID(id)
	if i < 0 {
		s.mu.Unlock()
		return false, ErrNotFound
	}
	u := s.d.Users[i]
	s.mu.Unlock()
	if subtle.ConstantTimeCompare([]byte(hash(old, u.Salt)), []byte(u.Hash)) != 1 {
		return false, nil
	}
	salt := random(16)
	hashed := hash(password, salt)

	s.mu.Lock()
	defer s.mu.Unlock()
	if i = s.userByID(id); i < 0 || s.d.Users[i].Hash != u.Hash {
		return false, nil
	}
	s.d.Users[i].Salt, s.d.Users[i].Hash = salt, hashed
	keep := tokenKey(keepToken)
	for k, v := range s.d.Sessions {
		if v.User == s.d.Users[i].Name && k != keep {
			delete(s.d.Sessions, k)
		}
	}
	return true, s.save()
}

func (s *Store) DeleteUser(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.userByID(id)
	if i < 0 {
		return ErrNotFound
	}
	u := s.d.Users[i]
	if u.Admin && s.admins() == 1 {
		return ErrLastAdmin
	}
	s.d.Users = slices.Delete(s.d.Users, i, i+1)
	for k, v := range s.d.Sessions {
		if v.User == u.Name {
			delete(s.d.Sessions, k)
		}
	}
	return s.save()
}

func (s *Store) userByID(id string) int {
	return slices.IndexFunc(s.d.Users, func(u User) bool { return u.ID == id })
}

func (s *Store) admins() int {
	n := 0
	for _, u := range s.d.Users {
		if u.Admin {
			n++
		}
	}
	return n
}
