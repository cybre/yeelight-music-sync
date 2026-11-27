// Package yeelight implements the subset of the Yeelight WiFi LAN protocol
// (https://www.yeelight.com/download/Yeelight_Inter-Operation_Spec.pdf) needed
// to discover a light, control it over its TCP control channel, and stream
// colour updates through music mode.
package yeelight

import (
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/rotisserie/eris"
)

const (
	// ssdpAddress is the multicast group Yeelight devices listen on for search requests.
	ssdpAddress = "239.255.255.250:1982"
	// lineEnding terminates every discovery header and control message.
	lineEnding = "\r\n"
	// defaultBulbPort is the TCP control port used when an address has no port.
	defaultBulbPort = 55443

	discoveryTimeout   = 3 * time.Second
	discoveryResend    = time.Second
	discoverySettle    = 500 * time.Millisecond
	dialTimeout        = 3 * time.Second
	commandTimeout     = 3 * time.Second
	musicAcceptTimeout = 5 * time.Second
	musicWriteTimeout  = time.Second
	musicStopTimeout   = time.Second
	// musicSendBuffer is ~40 colour commands, about half a second of updates.
	musicSendBuffer = 4096
	// windowSlack is how far below three quarters of its widest the bulb's
	// receive window may dip before that counts as commands waiting.
	windowSlack = 512
)

var (
	ErrNotConnected     = eris.New("bulb is not connected")
	ErrConnectionClosed = eris.New("bulb connection closed")
	ErrUnsupported      = eris.New("method not supported by bulb")
)

// PowerStatus is the software-managed power state reported by a light.
type PowerStatus string

const (
	PowerOn  PowerStatus = "on"
	PowerOff PowerStatus = "off"
)

// Effect selects whether a state change is applied instantly or gradually.
type Effect string

const (
	Sudden Effect = "sudden"
	Smooth Effect = "smooth"
)

// NewBulbFromAddress creates a Bulb for a known address: "ip", "ip:port", or
// a hardware address ("aa:bb:cc:dd:ee:ff"), by which it is found on the local
// network wherever the router puts it (see Bulb.Connect; Linux only).
// Without discovery its supported-method list is unknown, so every method is
// attempted.
func NewBulbFromAddress(address string) (*Bulb, error) {
	if mac, err := net.ParseMAC(address); err == nil && len(mac) == 6 {
		return newBulb(&bulbInfo{mac: mac}), nil
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, strconv.Itoa(defaultBulbPort))
	}

	addr, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, eris.Wrap(err, "parse bulb address")
	}

	return newBulb(&bulbInfo{addr: addr}), nil
}
