package ring

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestRing(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	to := c.LocalAddr().String()
	got, done := make(chan netip.Addr, 9), make(chan error, 1)
	go func() { done <- listen(ctx, c, func(a netip.Addr) { got <- a }) }()
	want := func(a string) {
		t.Helper()
		select {
		case x := <-got:
			if x.String() != a {
				t.Errorf("%s rang, want %s", x, a)
			}
		case <-time.After(5 * time.Second):
			t.Error("nothing rang, want", a)
		}
	}
	d, err := net.Dial("udp4", to)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.Write([]byte{1, 0, 0, 1, 0xff}) // as a doorbell does
	want("127.0.0.1")
	d.Write([]byte(prefix + "nonsense"))
	send(to, netip.MustParseAddr("192.0.2.7"))
	want("192.0.2.7")
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if Forward(t.Context(), "127.0.0.1:0", "nowhere") == nil {
		t.Error("forwarding to nowhere")
	}
}
