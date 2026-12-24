// Package ring notices when somebody presses a Tapo doorbell. The doorbell
// tells its own network with a packet to everybody on port 20005. What it says
// is encrypted, but it only does so when the button is pressed, so its address
// is enough.
package ring

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"
)

// Port is where doorbells announce that the button was pressed.
const Port = ":20005"

// prefix starts a message from Forward; the doorbell's address follows.
const prefix = "mirilla ring "

// Listen calls rang with the address of every doorbell that rings, until ctx ends.
func Listen(ctx context.Context, address string, rang func(netip.Addr)) error {
	c, err := net.ListenPacket("udp4", address)
	if err != nil {
		return err
	}
	return listen(ctx, c, rang)
}

func listen(ctx context.Context, c net.PacketConn, rang func(netip.Addr)) error {
	defer context.AfterFunc(ctx, func() { c.Close() })()
	defer c.Close()
	b := make([]byte, 2048)
	for {
		n, from, err := c.ReadFrom(b)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if a, ok := doorbell(b[:n], from); ok {
			rang(a)
		}
	}
}

func doorbell(message []byte, from net.Addr) (netip.Addr, bool) {
	if text, ok := strings.CutPrefix(string(message), prefix); ok {
		a, err := netip.ParseAddr(strings.TrimSpace(text))
		return a, err == nil
	}
	u, ok := from.(*net.UDPAddr)
	if !ok {
		return netip.Addr{}, false
	}
	return u.AddrPort().Addr().Unmap(), true
}

// Forward listens on a doorbell's network and passes rings on to a Mirilla
// that is somewhere else.
func Forward(ctx context.Context, address, to string) error {
	if _, _, err := net.SplitHostPort(to); err != nil {
		return errors.New("say where Mirilla is, for example 192.168.1.10" + Port)
	}
	slog.Info("passing on doorbells", "to", to)
	return Listen(ctx, address, func(a netip.Addr) {
		slog.Info("a doorbell rang", "address", a)
		for i := range 3 { // one may get lost on the way; Mirilla only counts the first
			if i > 0 {
				time.Sleep(200 * time.Millisecond)
			}
			if err := send(to, a); err != nil {
				slog.Warn("passing on a doorbell", "err", err)
			}
		}
	})
}

func send(to string, a netip.Addr) error {
	c, err := net.Dial("udp4", to)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte(prefix + a.String()))
	return err
}
