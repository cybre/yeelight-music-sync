package yeelight

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeepRadioAwakeSendsFillerUntilStopped(t *testing.T) {
	// Stands in for the bulb: counts the packets that arrive.
	listener, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	received := make(chan int, 1000)
	go func() {
		buf := make([]byte, 16)
		for {
			n, _, err := listener.ReadFromUDP(buf)
			if err != nil {
				return
			}
			received <- n
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		keepRadioAwake(ctx, netip.MustParseAddrPort(listener.LocalAddr().String()), 5*time.Millisecond)
		close(done)
	}()

	for range 5 {
		select {
		case n := <-received:
			assert.Equal(t, 1, n, "a single byte")
		case <-time.After(time.Second):
			t.Fatal("no filler arrived")
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the filler did not stop")
	}
	for len(received) > 0 {
		<-received
	}
	select {
	case <-received:
		t.Fatal("filler arrived after it was stopped")
	case <-time.After(50 * time.Millisecond):
	}
}
