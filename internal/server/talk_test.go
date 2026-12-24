package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/record"
	"github.com/loque036/mirilla/internal/store"
	"github.com/loque036/mirilla/internal/talk"
	"github.com/loque036/mirilla/internal/talk/talktest"
	"github.com/loque036/mirilla/web"
)

func TestTalk(t *testing.T) {
	bell := talktest.New(t, "tapo password")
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
	t.Cleanup(srv.Close)
	st.Setup("ana", "long enough")
	home, _ := st.SavePlace(store.Place{Name: "Home", TZ: "UTC"})
	st.SaveUser(store.UserForm{Name: "guest", Password: "long enough", Lang: "auto", Limited: true, Places: []string{home.ID}}, "")
	door, _ := st.SaveCamera(store.Camera{Name: "Door", Main: "rtsp://192.0.2.1/a", TZ: "UTC", Doorbell: "127.0.0.1"})
	token := func(name string) string {
		x, _, _ := st.Login(name, "long enough")
		return x
	}
	ana, guest := token("ana"), token("guest")

	// Setting it up: the password is tried, never shown, and not sent elsewhere.
	save := func(address, password string) (int, string) {
		b, _ := json.Marshal(map[string]string{"name": "Door", "main": "rtsp://192.0.2.1/a", "tz": "UTC", "doorbell": address, "talkPassword": password})
		r, _ := http.NewRequest("PUT", srv.URL+"/api/cameras/"+door.ID, bytes.NewReader(b))
		r.AddCookie(&http.Cookie{Name: cookieName, Value: ana})
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	secret := talk.Secret("tapo password")
	for _, x := range []struct {
		address, password string
		code              int
		want              string
	}{
		{"127.0.0.1", "", 200, `"talk":false`},
		{"", "tapo password", 400, "bad_doorbell"},
		{"127.0.0.1", "wrong", 422, "talk_login"},
		{"127.0.0.1", "tapo password", 200, `"talk":true`},
		{"127.0.0.1", "", 200, `"talk":true`},
		{"127.0.0.2", "", 400, "talk_password_again"},
	} {
		if code, out := save(x.address, x.password); code != x.code || !strings.Contains(out, x.want) || strings.Contains(out, secret) {
			t.Errorf("%q %q: %d %s", x.address, x.password, code, out)
		}
	}
	if c, _ := st.Camera(door.ID); c.Talk != secret || c.Doorbell != "127.0.0.1" {
		t.Error("saved", c)
	}

	call := func(token, origin string) (net.Conn, *bufio.Reader, int) {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, "GET /api/talk/%s HTTP/1.1\r\nHost: here\r\nOrigin: %s\r\nCookie: %s=%s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", door.ID, origin, cookieName, token)
		in := bufio.NewReader(c)
		res, err := http.ReadResponse(in, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode == 101 && res.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
			t.Error("wrong handshake")
		}
		return c, in, res.StatusCode
	}
	hear := func(in *bufio.Reader) string {
		var h [2]byte
		if _, err := io.ReadFull(in, h[:]); err != nil {
			return "closed"
		}
		b := make([]byte, h[1])
		io.ReadFull(in, b)
		return string(b)
	}
	if _, _, code := call(guest, "http://here"); code != 404 {
		t.Error("a guest may talk through a camera they can't see:", code)
	}
	if _, _, code := call(ana, "http://elsewhere"); code != 403 {
		t.Error("another website may talk:", code)
	}
	if _, _, code := call("", "http://here"); code != 401 {
		t.Error("anybody may talk:", code)
	}
	c, in, code := call(ana, "http://here")
	if x := hear(in); code != 101 || x != `{"state":"open"}` {
		t.Fatal(code, x)
	}
	_, other, _ := call(ana, "http://here")
	if x := hear(other); !strings.Contains(x, "talk_busy") {
		t.Error("two people at once:", x)
	}
	voice := bytes.Repeat([]byte("hello..."), 40)
	frame := append([]byte{0x82, 0x80 | 126, 1, 64, 1, 2, 3, 4}, voice...)
	for i := range voice {
		frame[8+i] ^= byte(i%4 + 1)
	}
	c.Write(frame)
	arrived := false
	for range 200 {
		if sound, _ := bell.Heard(); bytes.Contains(sound, voice) {
			arrived = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !arrived {
		t.Error("the voice didn't arrive")
	}
	// Logging out ends it, and somebody else can talk.
	st.Logout(ana)
	s.recheck()
	for x := hear(in); x != "closed"; x = hear(in) {
	}
	time.Sleep(100 * time.Millisecond)
	_, in, _ = call(token("ana"), "http://here")
	if x := hear(in); x != `{"state":"open"}` {
		t.Error("still busy:", x)
	}
	bell.HangUp()
	if x := hear(in); !strings.Contains(x, "talk_ended") {
		t.Error("the doorbell hung up:", x)
	}
}
