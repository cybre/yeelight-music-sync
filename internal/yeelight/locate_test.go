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

var (
	stripMAC = net.HardwareAddr{0xec, 0x4d, 0x3e, 0x83, 0x8e, 0xdb}
	otherMAC = net.HardwareAddr{0x02, 0, 0, 0, 0, 0x01}
)

func TestParseProcNetARP(t *testing.T) {
	table := parseProcNetARP([]byte(`IP address       HW type     Flags       HW address            Mask     Device
192.168.0.5      0x1         0x2         ec:4d:3e:83:8e:db     *        eth0
192.168.0.19     0x1         0x0         00:00:00:00:00:00     *        eth0
192.168.0.1      0x1         0x2         00:50:f1:80:00:00     *        eth0
`))
	require.Len(t, table, 2, "the incomplete entry is left out")
	assert.Equal(t, neighbour{addr: netip.MustParseAddr("192.168.0.5"), mac: stripMAC}, table[0])
	assert.Equal(t, netip.MustParseAddr("192.168.0.1"), table[1].addr)
}

func TestABulbCanBeGivenByItsHardwareAddress(t *testing.T) {
	b, err := NewBulbFromAddress("EC:4D:3E:83:8E:DB")
	require.NoError(t, err)
	assert.Equal(t, stripMAC, b.mac)
	assert.False(t, b.Addr().IsValid(), "not known until it is found")

	b, err = NewBulbFromAddress("192.168.0.5")
	require.NoError(t, err)
	assert.Nil(t, b.mac)
	assert.Equal(t, netip.MustParseAddrPort("192.168.0.5:55443"), b.Addr())
}

// fakeNetwork stands in for the neighbour table and the sweep: the table
// holds before until the sweep, then after.
type fakeNetwork struct {
	before, after []neighbour
	sweeps        int
}

func (n *fakeNetwork) locator() *locator {
	return &locator{
		neighbours: func() ([]neighbour, error) {
			if n.sweeps > 0 {
				return n.after, nil
			}
			return n.before, nil
		},
		sweep:  func() error { n.sweeps++; return nil },
		settle: 300 * time.Millisecond,
	}
}

// listen accepts (and drops) connections on a loopback address, standing
// in for a light's control port.
func listen(t *testing.T, address string) netip.AddrPort {
	t.Helper()
	ln, err := net.Listen("tcp", address)
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	return netip.MustParseAddrPort(ln.Addr().String())
}

func TestLocateChecksTheAddressAnswers(t *testing.T) {
	light := listen(t, "127.0.0.1:0")
	network := &fakeNetwork{before: []neighbour{
		{addr: netip.IPv6Loopback(), mac: stripMAC}, // its old address: nothing answers there
		{addr: light.Addr(), mac: stripMAC},
	}}

	conn, got, err := network.locator().locate(context.Background(), stripMAC, light.Port())
	require.NoError(t, err)
	conn.Close()
	assert.Equal(t, light.Addr(), got)
	assert.Zero(t, network.sweeps, "no sweep for a light the table already has")
}

func TestLocateSweepsForALightTheTableHasNotSeen(t *testing.T) {
	light := listen(t, "127.0.0.1:0")
	network := &fakeNetwork{after: []neighbour{{addr: light.Addr(), mac: stripMAC}}}

	conn, got, err := network.locator().locate(context.Background(), stripMAC, light.Port())
	require.NoError(t, err)
	conn.Close()
	assert.Equal(t, light.Addr(), got)
	assert.Equal(t, 1, network.sweeps)
}

func TestLocateReportsALightThatIsNowhere(t *testing.T) {
	network := &fakeNetwork{after: []neighbour{{addr: netip.MustParseAddr("127.0.0.1"), mac: otherMAC}}}
	l := network.locator()

	_, _, err := l.locate(context.Background(), stripMAC, 9)
	assert.ErrorContains(t, err, "no device with hardware address ec:4d:3e:83:8e:db")

	_, _, err = l.locate(context.Background(), stripMAC, 9)
	assert.ErrorContains(t, err, "no device with hardware address ec:4d:3e:83:8e:db")
	assert.Equal(t, 1, network.sweeps, "not swept again so soon")
}

func TestDialFollowsALightToItsNewAddress(t *testing.T) {
	light := listen(t, "127.0.0.1:0")
	// Last reached at an address where nothing answers any more.
	b := newBulb(&bulbInfo{mac: stripMAC, addr: netip.AddrPortFrom(netip.IPv6Loopback(), light.Port())})
	b.locator = (&fakeNetwork{before: []neighbour{{addr: light.Addr(), mac: stripMAC}}}).locator()

	conn, err := b.dial(context.Background())
	require.NoError(t, err)
	conn.Close()
	assert.Equal(t, light, b.Addr())
}

func TestDialLeavesAnotherDeviceAtTheOldAddress(t *testing.T) {
	impostor := listen(t, "127.0.0.1:0")
	newAddress := netip.AddrPortFrom(netip.IPv6Loopback(), impostor.Port()).String()
	ln, err := net.Listen("tcp", newAddress)
	if err != nil {
		t.Skip("no IPv6 loopback to stand in for the light's new address:", err)
	}
	ln.Close()
	light := listen(t, newAddress)
	b := newBulb(&bulbInfo{mac: stripMAC, addr: impostor})
	b.locator = (&fakeNetwork{before: []neighbour{
		{addr: impostor.Addr(), mac: otherMAC}, // took the light's old address
		{addr: light.Addr(), mac: stripMAC},
	}}).locator()

	conn, err := b.dial(context.Background())
	require.NoError(t, err)
	conn.Close()
	assert.Equal(t, light, b.Addr())
}

func TestDialWithoutAHardwareAddressStaysPut(t *testing.T) {
	b := newBulb(&bulbInfo{addr: netip.MustParseAddrPort("[::1]:9")})
	b.locator = nil // a light given by its address is never looked up
	_, err := b.dial(context.Background())
	assert.ErrorContains(t, err, "connect to bulb [::1]:9")
}
