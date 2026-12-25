package store

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
)

// MostKeys is how many access keys there can be.
const MostKeys = 20

var ErrTooManyKeys = errors.New("too_many_keys")

// Key lets a program at home in, such as Home Assistant. It can watch live,
// hear what happens and switch recording on and off, nothing else.
type Key struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Hash string    `json:"hash"`
	Made time.Time `json:"made"`
}

// HomeID tells this Mirilla from others.
func (s *Store) HomeID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d.Home
}

func (s *Store) Keys() []Key {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.d.Keys)
}

// AddKey makes a key. Its secret is not kept and can't be shown again.
func (s *Store) AddKey(name string) (k Key, secret string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.d.Keys) >= MostKeys {
		return k, "", ErrTooManyKeys
	}
	secret = "mirilla_" + random(24)
	k = Key{ID: "key_" + random(6), Name: name, Hash: tokenKey(secret), Made: time.Now().UTC().Truncate(time.Second)}
	s.d.Keys = append(s.d.Keys, k)
	return k, secret, s.save()
}

func (s *Store) DeleteKey(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.d.Keys, func(k Key) bool { return k.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	s.d.Keys = slices.Delete(s.d.Keys, i, i+1)
	return s.save()
}

// Key finds the key a secret belongs to.
func (s *Store) Key(secret string) (Key, bool) {
	h := tokenKey(secret)
	for _, k := range s.Keys() {
		if subtle.ConstantTimeCompare([]byte(k.Hash), []byte(h)) == 1 {
			return k, true
		}
	}
	return Key{}, false
}

// Ticket opens the live video of one camera for as long as the key exists. It
// can be part of an address, where the key itself should never be.
func (k Key) Ticket(camera string) string {
	m := hmac.New(sha256.New, []byte(k.Hash))
	m.Write([]byte("video " + camera))
	return k.ID + "." + hex.EncodeToString(m.Sum(nil)[:20])
}

func (s *Store) GoodTicket(ticket, camera string) bool {
	id, _, _ := strings.Cut(ticket, ".")
	for _, k := range s.Keys() {
		if k.ID == id {
			return hmac.Equal([]byte(k.Ticket(camera)), []byte(ticket))
		}
	}
	return false
}
