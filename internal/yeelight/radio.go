package yeelight

import (
	"context"
	"net"
	"net/netip"
	"time"
)

const (
	// radioWakeInterval is how often a filler packet goes to the bulb while
	// it is in music mode.
	radioWakeInterval = 20 * time.Millisecond
	// discardPort is where packets sent only to be sent go (the filler, and
	// the sweep in locate.go): a device has nothing listening there, so the
	// packet costs it next to nothing.
	discardPort = 9
)

// keepRadioAwake sends a one-byte UDP packet to addr every interval until ctx
// ends.
//
// The bulb's Wi-Fi saves power by napping between packets and only fetching
// what the router holds for it every 100 ms or so. Measured on a Light Strip
// Pro, commands then take anywhere from 5 to 180 ms to arrive (and up to half
// a second when they are sparse), next to the router as much as across the
// room, so flashes land unevenly around the beat. With a packet every 30 ms
// or less the radio stays awake and commands arrive in about 8 ms. The filler
// never reaches the bulb's command handling, so it takes none of the 50 or so
// commands a second the bulb can process.
func keepRadioAwake(ctx context.Context, addr netip.AddrPort, interval time.Duration) {
	conn, err := net.ListenUDP("udp", nil)
	if err != nil {
		return // no filler: the light still works, with less even timing
	}
	defer conn.Close()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	filler := []byte{0}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Errors (the network going away, say) are the command
			// connection's to report.
			_, _ = conn.WriteToUDPAddrPort(filler, addr)
		}
	}
}
