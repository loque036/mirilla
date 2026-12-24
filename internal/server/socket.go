package server

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	opText   = 1
	opBinary = 2
	opClose  = 8
	opPing   = 9
	opPong   = 10

	mostMessage = 16 << 10
)

var errSocket = errors.New("not a WebSocket message this understands")

// socket is the server's end of a WebSocket, just enough for short messages.
type socket struct {
	conn net.Conn
	in   *bufio.Reader
	mu   sync.Mutex // one message at a time
}

// upgrade turns a request into a socket, or answers why it can't.
func upgrade(w http.ResponseWriter, r *http.Request) (*socket, bool) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" || key == "" {
		fail(w, 400, "bad_request")
		return nil, false
	}
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		fail(w, 500, "server")
		return nil, false
	}
	conn.SetDeadline(time.Time{})
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	s := &socket{conn: conn, in: rw.Reader}
	conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")
	if err != nil {
		conn.Close()
		return nil, false
	}
	return s, true
}

// read waits for the next message with content.
func (s *socket) read(patience time.Duration) ([]byte, error) {
	for {
		s.conn.SetReadDeadline(time.Now().Add(patience))
		var h [2]byte
		if _, err := io.ReadFull(s.in, h[:]); err != nil {
			return nil, err
		}
		op, n := h[0]&15, uint64(h[1]&127)
		if h[0]&0xF0 != 0x80 || h[1]&0x80 == 0 { // in pieces, or not masked
			return nil, errSocket
		}
		if n == 126 {
			var b [2]byte
			if _, err := io.ReadFull(s.in, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		}
		if n > mostMessage { // also the longest kind, marked by 127
			return nil, errSocket
		}
		var mask [4]byte
		if _, err := io.ReadFull(s.in, mask[:]); err != nil {
			return nil, err
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(s.in, b); err != nil {
			return nil, err
		}
		for i := range b {
			b[i] ^= mask[i%4]
		}
		switch op {
		case opText, opBinary:
			return b, nil
		case opClose:
			return nil, io.EOF
		case opPing:
			if err := s.write(opPong, b); err != nil {
				return nil, err
			}
		}
	}
}

// write sends a short message.
func (s *socket) write(op byte, b []byte) error {
	if len(b) > 125 {
		return errSocket
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := s.conn.Write(append([]byte{0x80 | op, byte(len(b))}, b...))
	return err
}

func (s *socket) say(key, value string) error {
	b, _ := json.Marshal(map[string]string{key: value})
	return s.write(opText, b)
}

func (s *socket) close() {
	s.write(opClose, nil)
	s.conn.Close()
}
