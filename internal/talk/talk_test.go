package talk_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/loque036/mirilla/internal/talk"
	"github.com/loque036/mirilla/internal/talk/talktest"
)

const here = "127.0.0.1"

func TestTalk(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		d := talktest.New(t, "tapo password")
		d.Fresh = fresh
		if err := talk.Check(t.Context(), here, talk.Secret("wrong")); err != talk.ErrLogin {
			t.Error("wrong password:", err)
		}
		c, err := talk.Dial(t.Context(), here, talk.Secret("tapo password"))
		if err != nil {
			t.Fatal(fresh, err)
		}
		voice := make([]byte, 1000)
		for i := range voice {
			voice[i] = byte(i)
		}
		if err := c.Write(voice); err != nil {
			t.Fatal(err)
		}
		// Much more than fits: the rest is left out, not played late.
		for range 60 {
			c.Write(make([]byte, 320))
		}
		var sound []byte
		var times []uint64
		for range 100 {
			if sound, times = d.Heard(); len(sound) > 8000 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		const quiet = talk.Rate * 3 / 10
		if len(sound) < quiet+1000 || !bytes.Equal(sound[quiet:quiet+1000], voice) || bytes.Count(sound[:quiet], []byte{0xD5}) != quiet {
			t.Fatal("the voice didn't arrive as it was", len(sound))
		}
		if len(sound) > 11_000 {
			t.Error("the voice is late by", len(sound), "samples")
		}
		for i := 1; i < len(times); i++ {
			if times[i] <= times[i-1] {
				t.Fatal("time goes back", times[i-1], times[i])
			}
		}
		select {
		case <-c.Gone():
			t.Error("gone too early")
		default:
		}
		d.HangUp()
		select {
		case <-c.Gone():
		case <-time.After(5 * time.Second):
			t.Error("nobody noticed that the doorbell hung up")
		}
		c.Close()
	}
}

func TestNobodyThere(t *testing.T) {
	old := talk.Port
	defer func() { talk.Port = old }()
	talk.Port = "1"
	if _, err := talk.Dial(context.Background(), here, "x"); err != talk.ErrUnreachable {
		t.Error(err)
	}
}
