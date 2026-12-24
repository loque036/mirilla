// Package talktest pretends to be a doorbell with a speaker.
package talktest

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/loque036/mirilla/internal/talk"
)

type Doorbell struct {
	// Fresh makes it close the connection after asking for a login.
	Fresh bool

	t      *testing.T
	secret string
	mu     sync.Mutex
	sound  []byte
	times  []uint64
	conn   net.Conn
}

// New starts a doorbell at 127.0.0.1 and makes talk use it.
func New(t *testing.T, password string) *Doorbell {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	old := talk.Port
	_, talk.Port, _ = net.SplitHostPort(l.Addr().String())
	d := &Doorbell{t: t, secret: talk.Secret(password)}
	var all sync.WaitGroup
	all.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			all.Go(func() { d.serve(c) })
		}
	})
	t.Cleanup(func() {
		l.Close()
		d.HangUp()
		all.Wait()
		talk.Port = old
	})
	return d
}

// Heard returns the sound so far, and when each part of it should be played.
func (d *Doorbell) Heard() ([]byte, []uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]byte{}, d.sound...), append([]uint64{}, d.times...)
}

func (d *Doorbell) HangUp() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn != nil {
		d.conn.Close()
	}
}

func (d *Doorbell) serve(c net.Conn) {
	defer c.Close()
	in := bufio.NewReader(c)
	for {
		r, err := http.ReadRequest(in)
		if err != nil {
			return
		}
		proof := r.Header.Get("Authorization")
		if proof == "" {
			io.WriteString(c, "HTTP/1.0 401 Unauthorized\r\nContent-Length: 0\r\nWWW-Authenticate: Digest realm=\"R\",algorithm=\"MD5\",encrypt_type=\"3\",qop=\"auth\",nonce=\"N\",opaque=\"O\"\r\nConnection: close\r\n\r\n")
			if d.Fresh {
				return
			}
			continue
		}
		_, rest, _ := strings.Cut(proof, `cnonce="`)
		cnonce, _, _ := strings.Cut(rest, `"`)
		if !strings.Contains(proof, `response="`+talk.Proof(d.secret, "R", "N", cnonce)+`"`) {
			io.WriteString(c, "HTTP/1.0 401 Unauthorized\r\n\r\n")
			return
		}
		io.WriteString(c, "HTTP/1.0 200 OK\r\n\r\n")
		break
	}
	d.mu.Lock()
	d.conn = c
	d.mu.Unlock()
	count := -1
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		if !strings.HasPrefix(line, "--") {
			continue
		}
		h, err := textproto.NewReader(in).ReadMIMEHeader()
		if err != nil {
			return
		}
		n, _ := strconv.Atoi(h.Get("Content-Length"))
		b := make([]byte, n)
		if _, err := io.ReadFull(in, b); err != nil {
			return
		}
		if h.Get("Content-Type") == "application/json" {
			const answer = `{"type":"response","seq":3,"params":{"error_code":0,"session_id":"7"}}`
			fmt.Fprintf(c, "----device-stream-boundary--\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s\r\n", len(answer), answer)
			continue
		}
		if h.Get("X-Session-Id") != "7" || n%188 != 0 {
			d.t.Error("a strange part:", h, n)
		}
		for ; len(b) > 0; b = b[188:] {
			p := b[:188]
			if p[0] != 0x47 {
				d.t.Error("not a transport stream")
			}
			if binary.BigEndian.Uint16(p[1:])&0x1FFF != 0x100 {
				continue
			}
			if x := int(p[3] & 15); count >= 0 && x != (count+1)&15 {
				d.t.Error("a packet is missing")
			}
			count = int(p[3] & 15)
			data := p[4:]
			if p[3]&0x20 != 0 {
				data = data[1+data[0]:]
			}
			d.mu.Lock()
			if p[1]&0x40 != 0 {
				q := data[9:14]
				d.times = append(d.times, uint64(q[0]>>1&7)<<30|uint64(q[1])<<22|uint64(q[2]>>1)<<15|uint64(q[3])<<7|uint64(q[4]>>1))
				data = data[14:]
			}
			d.sound = append(d.sound, data...)
			d.mu.Unlock()
		}
	}
}
