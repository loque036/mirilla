// Package talk sends a voice to the speaker of a Tapo doorbell. TP-Link doesn't
// document how; this does the same as go2rtc.
package talk

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	ErrUnreachable = errors.New("talk_unreachable")
	ErrLogin       = errors.New("talk_login")
	ErrRefused     = errors.New("talk_refused")
)

// Port is where doorbells listen.
var Port = "8800"

const (
	// Rate is the number of samples per second. Each is one A-law byte.
	Rate = 8000
	// cushion is the silence sent first. It hides hiccups of the network.
	cushion = Rate * 3 / 10
	// most is how far the voice may run ahead before some of it is left out,
	// so that a hiccup doesn't delay the rest of the conversation.
	most = Rate

	patience = 5 * time.Second
	silence  = 0xD5 // in A-law
)

// Secret is what the doorbell knows of the password of the Tapo account. The
// password itself isn't needed after this.
func Secret(password string) string {
	b := sha256.Sum256([]byte(password))
	return strings.ToUpper(hex.EncodeToString(b[:]))
}

// Call is an open line to a doorbell's speaker.
type Call struct {
	conn    net.Conn
	session string
	gone    chan struct{}

	mu    sync.Mutex
	start time.Time
	sent  int // samples
	out   packer
}

// Check only logs in.
func Check(ctx context.Context, address, secret string) error {
	conn, _, err := login(ctx, address, secret)
	if err == nil {
		conn.Close()
	}
	return err
}

// Dial opens a line. Close it, or nobody else can talk.
func Dial(ctx context.Context, address, secret string) (*Call, error) {
	conn, in, err := login(ctx, address, secret)
	if err != nil {
		return nil, err
	}
	defer context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })()
	c := &Call{conn: conn, gone: make(chan struct{})}
	if err := c.open(in); err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	go func() {
		io.Copy(io.Discard, in)
		close(c.gone)
	}()
	c.start = time.Now()
	if err := c.send("audio/mp2t", tables()); err != nil {
		c.Close()
		return nil, ErrUnreachable
	}
	if err := c.Write(bytes.Repeat([]byte{silence}, cushion)); err != nil {
		c.Close()
		return nil, ErrUnreachable
	}
	return c, nil
}

func (c *Call) open(in *bufio.Reader) error {
	if err := c.send("application/json", []byte(`{"params":{"talk":{"mode":"aec"},"method":"get"},"seq":3,"type":"request"}`)); err != nil {
		return ErrUnreachable
	}
	parts := multipart.NewReader(in, "--device-stream-boundary--")
	for {
		p, err := parts.NextRawPart()
		if err != nil {
			return ErrRefused
		}
		if !strings.Contains(p.Header.Get("Content-Type"), "json") {
			continue
		}
		var v struct {
			Params struct {
				Session string `json:"session_id"`
			} `json:"params"`
		}
		if err := json.NewDecoder(io.LimitReader(p, 64<<10)).Decode(&v); err != nil {
			return ErrRefused
		}
		c.session = v.Params.Session
		if c.session == "" || strings.ContainsAny(c.session, "\r\n") {
			return ErrRefused
		}
		return nil
	}
}

func (c *Call) send(kind string, body []byte) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "----client-stream-boundary--\r\nContent-Type: %s\r\n", kind)
	if c.session != "" {
		fmt.Fprintf(&b, "X-If-Encrypt: 0\r\nX-Session-Id: %s\r\n", c.session)
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(body))
	b.Write(body)
	if c.session == "" {
		b.WriteString("\r\n")
	}
	c.conn.SetWriteDeadline(time.Now().Add(patience))
	_, err := b.WriteTo(c.conn)
	return err
}

// Write sends sound in A-law. It doesn't wait until it has been played.
func (c *Call) Write(sound []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := int(time.Since(c.start) * Rate / time.Second)
	if c.sent > now+most {
		return nil
	}
	c.sent = max(c.sent, now)
	for len(sound) > 0 {
		n := min(len(sound), Rate/25)
		if err := c.send("audio/mp2t", c.out.pack(c.sent, sound[:n])); err != nil {
			return err
		}
		c.sent += n
		sound = sound[n:]
	}
	return nil
}

// Gone is closed when the doorbell hangs up.
func (c *Call) Gone() <-chan struct{} { return c.gone }

func (c *Call) Close() error { return c.conn.Close() }

/* logging in */

var fields = regexp.MustCompile(`(\w+)="([^"]*)"`)

func login(ctx context.Context, address, secret string) (net.Conn, *bufio.Reader, error) {
	host := net.JoinHostPort(address, Port)
	d := net.Dialer{Timeout: patience}
	conn, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, nil, ErrUnreachable
	}
	defer context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })()
	conn.SetDeadline(time.Now().Add(2 * patience))
	in := bufio.NewReader(conn)
	ask := func(proof string) (*http.Response, error) {
		_, err := fmt.Fprintf(conn, "POST /stream HTTP/1.1\r\nHost: %s\r\nContent-Type: multipart/mixed; boundary=--client-stream-boundary--\r\n%sContent-Length: 0\r\n\r\n", host, proof)
		if err != nil {
			return nil, err
		}
		return http.ReadResponse(in, nil)
	}
	fail := func(err error) (net.Conn, *bufio.Reader, error) {
		conn.Close()
		return nil, nil, err
	}
	res, err := ask("")
	if err != nil {
		return fail(ErrUnreachable)
	}
	// Its body isn't read: the doorbells send none, and leave the end open.
	f := map[string]string{}
	for _, m := range fields.FindAllStringSubmatch(res.Header.Get("WWW-Authenticate"), -1) {
		f[m[1]] = m[2]
	}
	// Older devices want an MD5 of the password, which isn't kept.
	if res.StatusCode != http.StatusUnauthorized || f["nonce"] == "" || f["encrypt_type"] != "3" {
		return fail(ErrRefused)
	}
	cnonce := strings.ToLower(rand.Text())
	proof := Proof(secret, f["realm"], f["nonce"], cnonce)
	line := fmt.Sprintf(`Authorization: Digest username="admin", realm="%s", nonce="%s", uri="/stream", qop=auth, nc=00000001, cnonce="%s", response="%s"`, f["realm"], f["nonce"], cnonce, proof)
	if f["opaque"] != "" {
		line += fmt.Sprintf(`, opaque="%s", algorithm=MD5`, f["opaque"])
	}
	res, err = ask(line + "\r\n")
	if err != nil && ctx.Err() == nil {
		// Some close the connection after the first answer.
		conn.Close()
		if conn, err = d.DialContext(ctx, "tcp", host); err != nil {
			return nil, nil, ErrUnreachable
		}
		conn.SetDeadline(time.Now().Add(2 * patience))
		in = bufio.NewReader(conn)
		res, err = ask(line + "\r\n")
	}
	switch {
	case err != nil:
		return fail(ErrUnreachable)
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return fail(ErrLogin)
	case res.StatusCode != http.StatusOK:
		return fail(ErrRefused)
	}
	return conn, in, nil
}

// Proof shows that the secret is known, without telling it.
func Proof(secret, realm, nonce, cnonce string) string {
	return hash(hash("admin", realm, secret), nonce, "00000001", cnonce, "auth", hash("POST", "/stream"))
}

func hash(parts ...string) string {
	b := md5.Sum([]byte(strings.Join(parts, ":")))
	return hex.EncodeToString(b[:])
}
