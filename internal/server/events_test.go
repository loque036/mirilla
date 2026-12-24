package server

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/record"
	"github.com/loque036/mirilla/internal/store"
	"github.com/loque036/mirilla/web"
)

func TestRings(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	library, err := record.OpenLibrary(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, nil, record.New(library, st), web.Files)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close) // after the connections below have ended
	if err := st.Setup("ana", "long enough"); err != nil {
		t.Fatal(err)
	}
	home, _ := st.SavePlace(store.Place{Name: "Home", TZ: "UTC"})
	if _, err := st.SaveUser(store.UserForm{Name: "guest", Password: "long enough", Lang: "auto", Limited: true, Places: []string{home.ID}}, ""); err != nil {
		t.Fatal(err)
	}
	st.SaveCamera(store.Camera{Name: "Door", TZ: "UTC", PlaceID: home.ID, Doorbell: "192.0.2.7"})
	st.SaveCamera(store.Camera{Name: "Office", TZ: "UTC", Doorbell: "192.0.2.8"})

	listen := func(name string) *bufio.Scanner {
		token, ok, err := st.Login(name, "long enough")
		if !ok || err != nil {
			t.Fatal(ok, err)
		}
		r, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/api/events", nil)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		res, err := http.DefaultClient.Do(r)
		if err != nil || res.StatusCode != 200 {
			t.Fatal(res, err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return bufio.NewScanner(res.Body)
	}
	next := func(in *bufio.Scanner) string {
		got := make(chan string, 1)
		go func() {
			for in.Scan() {
				if text, ok := strings.CutPrefix(in.Text(), "data: "); ok {
					got <- text
					return
				}
			}
			got <- "closed"
		}()
		select {
		case x := <-got:
			return x
		case <-time.After(5 * time.Second):
			return "nothing"
		}
	}
	ana, guest := listen("ana"), listen("guest")
	ring := func(a string) { s.Rang(netip.MustParseAddr(a)) }
	ring("192.0.2.99") // nobody's
	ring("192.0.2.8")
	ring("192.0.2.8") // the same press
	ring("192.0.2.7")
	if x := next(ana); !strings.Contains(x, `"type":"ring"`) || !strings.Contains(x, `"Office"`) {
		t.Error(x)
	}
	if x := next(ana); !strings.Contains(x, `"Door"`) {
		t.Error("one press rang twice:", x)
	}
	if x := next(guest); !strings.Contains(x, `"Door"`) {
		t.Error("a guest heard about a camera they may not see:", x)
	}
	if x := next(listen("guest")); !strings.Contains(x, `"Door"`) {
		t.Error("just missed it:", x)
	}
	if res, err := http.Get(srv.URL + "/api/events"); err != nil || res.StatusCode != 401 {
		t.Error("without logging in", res, err)
	}
	for a, good := range map[string]bool{"": true, "192.0.2.7": true, "door": false, "192.0.2.7:80": false} {
		if goodDoorbell(store.Camera{Doorbell: a}) != good {
			t.Error(a)
		}
	}
}
