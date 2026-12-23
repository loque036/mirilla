package record

import (
	"bufio"
	"errors"
	"io"
	"slices"
	"time"
)

// FFmpeg hands over the camera's video as an MPEG transport stream: packets of
// 188 bytes that can be cut at any key frame and simply put one after another.
const (
	packetSize = 188
	pidTables  = 0      // which programs there are
	pidProgram = 0x1000 // which streams the program has
	pidVideo   = 0x100  // FFmpeg numbers streams from here, and video comes first
	maxChunk   = 48 << 20
)

var (
	errStream = errors.New("unexpected data from ffmpeg")
	errClock  = errors.New("the camera's clock jumped")
	errKeys   = errors.New("the camera sends no key frames")
)

// chunk is a key frame and everything up to the next one.
type chunk struct {
	data    []byte
	at, end time.Time
	length  time.Duration // by the camera's own clock
}

// split cuts a transport stream into chunks. head must come before the first
// chunk of a file. When the stream ends, the unfinished chunk is passed on too.
func split(r io.Reader, now func() time.Time, add func(head []byte, c chunk)) error {
	in := bufio.NewReaderSize(r, 64<<10)
	var tables, program []byte
	var cur chunk
	var began time.Duration
	var clock ptsClock
	head := func() []byte { return slices.Concat(tables, program) }
	defer func() {
		if len(cur.data) > 0 {
			cur.end = now()
			if cur.end.Before(cur.at) {
				cur.end = cur.at
			}
			cur.length = cur.end.Sub(cur.at)
			add(head(), cur)
		}
	}()
	p := make([]byte, packetSize)
	for {
		if _, err := io.ReadFull(in, p); err != nil {
			return err
		}
		if p[0] != 0x47 {
			return errStream
		}
		switch pid := int(p[1]&0x1f)<<8 | int(p[2]); {
		case pid == pidTables:
			tables = slices.Clone(p)
			continue
		case pid == pidProgram:
			program = slices.Clone(p)
			continue
		case pid < pidVideo:
			continue
		case pid == pidVideo:
			if pts, ok := keyFrame(p); ok {
				at, err := clock.time(pts, now())
				if err != nil {
					return err
				}
				if len(cur.data) > 0 {
					cur.end = at
					if cur.length = clock.last - began; cur.length < 0 {
						cur.length = 0
					}
					add(head(), cur)
				}
				began = clock.last
				cur = chunk{at: at, data: make([]byte, 0, max(len(cur.data)*9/8, 64<<10))}
			}
		}
		if cur.at.IsZero() {
			continue // nothing can be shown before the first key frame
		}
		if len(cur.data) > maxChunk {
			return errKeys
		}
		cur.data = append(cur.data, p...)
	}
}

// keyFrame returns the time stamp of a packet that starts a key frame.
func keyFrame(p []byte) (time.Duration, bool) {
	starts, adaptation := p[1]&0x40 != 0, p[3]&0x20 != 0
	if !starts || !adaptation || p[4] == 0 || p[5]&0x40 == 0 {
		return 0, false
	}
	at := 5 + int(p[4])
	if at+14 > packetSize {
		return 0, false
	}
	b := p[at:]
	if b[0] != 0 || b[1] != 0 || b[2] != 1 || b[7]&0x80 == 0 {
		return 0, false
	}
	pts := int64(b[9]>>1&7)<<30 | int64(b[10])<<22 | int64(b[11]>>1)<<15 | int64(b[12])<<7 | int64(b[13]>>1)
	return time.Duration(pts) * time.Second / 90_000, true
}

// ptsClock turns the camera's time stamps into real time. They are steadier
// than the moment of arrival, which depends on the network.
type ptsClock struct {
	zero    time.Time
	started bool
	last    time.Duration
	round   time.Duration
}

// Time stamps start again from zero after this long.
const ptsRound = (1 << 33) * time.Second / 90_000

func (c *ptsClock) time(pts time.Duration, now time.Time) (time.Time, error) {
	if c.started && pts+c.round < c.last-ptsRound/2 {
		c.round += ptsRound
	}
	pts += c.round
	c.last = pts
	zero := now.Add(-pts)
	if !c.started {
		c.zero, c.started = zero, true
	}
	switch late := zero.Sub(c.zero); {
	case late > 5*time.Second, late < -15*time.Second:
		return now, errClock
	case late < 0: // the first pictures arrive in a burst; later ones are punctual
		c.zero = zero
	default: // two clocks never run equally fast
		c.zero = c.zero.Add(late / 50)
	}
	return c.zero.Add(pts), nil
}
