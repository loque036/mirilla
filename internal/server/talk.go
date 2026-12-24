package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/loque036/mirilla/internal/talk"
)

// longestTalk ends a conversation somebody forgot about.
const longestTalk = 10 * time.Minute

// talk passes a voice on to a doorbell. The browser sends A-law sound once it
// has been told that the line is open.
func (s *Server) talk(w http.ResponseWriter, r *http.Request) {
	c, ctx, done, ok := s.enter(w, r)
	defer done()
	if !ok {
		return
	}
	if !c.CanTalk() {
		fail(w, 404, "not_found")
		return
	}
	sock, ok := upgrade(w, r)
	if !ok {
		return
	}
	defer sock.close()
	s.mu.Lock()
	busy := s.talking[c.Doorbell]
	s.talking[c.Doorbell] = true
	s.mu.Unlock()
	if busy {
		sock.say("error", "talk_busy")
		return
	}
	defer func() {
		s.mu.Lock()
		delete(s.talking, c.Doorbell)
		s.mu.Unlock()
	}()

	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	line, err := talk.Dial(dctx, c.Doorbell, c.Talk)
	cancel()
	if err != nil {
		slog.Warn("can't talk through the doorbell", "camera", c.Name, "err", err)
		sock.say("error", err.Error())
		return
	}
	defer line.Close()
	if sock.say("state", "open") != nil {
		return
	}
	slog.Info("talking through the doorbell", "camera", c.Name)
	ctx, stop := context.WithTimeout(ctx, longestTalk)
	defer stop()
	go func() {
		select {
		case <-ctx.Done():
		case <-line.Gone():
			sock.say("error", "talk_ended")
		}
		sock.close() // ends the loop below
	}()
	for {
		sound, err := sock.read(15 * time.Second)
		if err != nil {
			return
		}
		if line.Write(sound) != nil {
			sock.say("error", "talk_ended")
			return
		}
	}
}
