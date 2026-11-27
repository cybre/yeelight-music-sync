package yeelight

import (
	"bufio"
	"bytes"
	"context"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rotisserie/eris"
)

// Finding a light by its hardware address. The router may give a light a new
// IP address (after a power cut, say), and discovery doesn't always reach it,
// but its hardware address stays the same. The operating system's neighbour
// (ARP) table maps the addresses of devices it has talked to recently to
// their hardware addresses; for one it hasn't, a packet to every address on
// the local network makes it ask them all.

const (
	// locateProbeTimeout is how long an address may take to accept a
	// connection on the light's port to count as the light.
	locateProbeTimeout = 500 * time.Millisecond
	// locatePoll is how often the neighbour table is read while waiting for
	// the light after the sweep.
	locatePoll = 250 * time.Millisecond
	// locateSettle is how long the neighbour table is watched for the light
	// after the sweep.
	locateSettle = 2 * time.Second
	// sweepInterval is the least time between sweeps. A light that is
	// switched off is looked for on every attempt to reconnect, and each
	// sweep has the machine ask the whole network for every address on it.
	sweepInterval = 30 * time.Second
	// maxSweepHosts is the largest network swept; bigger ones (wider than a
	// /22) are skipped rather than flooded.
	maxSweepHosts = 1022
)

// neighbour is an entry of the neighbour table.
type neighbour struct {
	addr netip.Addr
	mac  net.HardwareAddr
}

// locator finds a light by its hardware address. Tests replace its fields.
type locator struct {
	neighbours func() ([]neighbour, error) // reads the system's neighbour table
	sweep      func() error                // makes every device on the local networks answer
	settle     time.Duration               // how long the table is watched for the light after a sweep
	sweptAt    time.Time                   // when the local networks were last swept
}

func newLocator() *locator {
	return &locator{neighbours: neighbourTable, sweep: sweep, settle: locateSettle}
}

// locate connects to the device with hardware address mac on port, at the
// first IPv4 address that accepts the connection: among those the neighbour
// table already holds for it, then among those it holds after a sweep of the
// local networks (see sweepInterval). It returns the connection and the
// address.
func (l *locator) locate(ctx context.Context, mac net.HardwareAddr, port uint16) (net.Conn, netip.Addr, error) {
	if conn, addr, err := l.answering(ctx, mac, port); err != nil || conn != nil {
		return conn, addr, err
	}
	if time.Since(l.sweptAt) < sweepInterval {
		return nil, netip.Addr{}, errNotAnswering(mac)
	}
	if err := l.sweep(); err != nil {
		return nil, netip.Addr{}, err
	}
	l.sweptAt = time.Now()
	deadline := l.sweptAt.Add(l.settle)
	for {
		if conn, addr, err := l.answering(ctx, mac, port); err != nil || conn != nil {
			return conn, addr, err
		}
		if time.Now().After(deadline) {
			return nil, netip.Addr{}, errNotAnswering(mac)
		}
		select {
		case <-ctx.Done():
			return nil, netip.Addr{}, ctx.Err()
		case <-time.After(locatePoll):
		}
	}
}

func errNotAnswering(mac net.HardwareAddr) error {
	return eris.Errorf("no device with hardware address %s answers on the local network", mac)
}

// answering connects to the first address the neighbour table holds for mac
// that accepts a connection on port; the connection is nil if none does.
// The table can still hold a device's old address, and another device may
// since have been given it, hence the check.
func (l *locator) answering(ctx context.Context, mac net.HardwareAddr, port uint16) (net.Conn, netip.Addr, error) {
	table, err := l.neighbours()
	if err != nil {
		return nil, netip.Addr{}, err
	}
	dialer := net.Dialer{Timeout: locateProbeTimeout}
	for _, n := range table {
		if !bytes.Equal(n.mac, mac) {
			continue
		}
		conn, err := dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(n.addr, port).String())
		if err == nil {
			return conn, n.addr, nil
		}
		if ctx.Err() != nil {
			return nil, netip.Addr{}, ctx.Err()
		}
	}
	return nil, netip.Addr{}, nil
}

// heldByAnother reports whether the neighbour table holds addr for a device
// other than mac.
func (l *locator) heldByAnother(addr netip.Addr, mac net.HardwareAddr) bool {
	table, _ := l.neighbours()
	i := slices.IndexFunc(table, func(n neighbour) bool { return n.addr == addr })
	return i >= 0 && !bytes.Equal(table[i].mac, mac)
}

// sweep sends a one-byte UDP packet to every address on the machine's local
// IPv4 networks, which makes it look up each one's hardware address. The
// packets go to the discard port; nothing needs to answer them.
func sweep() error {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return eris.Wrap(err, "sweep the local network")
	}
	defer conn.Close()
	for _, own := range localNetworks() {
		network := own.Masked()
		hosts := 1<<(32-network.Bits()) - 2
		if hosts < 1 || hosts > maxSweepHosts {
			continue
		}
		addr := network.Addr().Next() // skip the network address
		for range hosts {
			if addr != own.Addr() {
				_, _ = conn.WriteToUDPAddrPort([]byte{0}, netip.AddrPortFrom(addr, discardPort))
			}
			addr = addr.Next()
		}
	}
	return nil
}

// localNetworks returns the IPv4 address and network of each interface that
// is up, other than loopback.
func localNetworks() []netip.Prefix {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var nets []netip.Prefix
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			// An interface address prints as "ip/bits".
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
				nets = append(nets, p)
			}
		}
	}
	return nets
}

// parseProcNetARP reads Linux's /proc/net/arp:
//
//	IP address       HW type     Flags       HW address            Mask     Device
//	192.168.0.5      0x1         0x2         ec:4d:3e:83:8e:db     *        eth0
//
// keeping complete entries (flag 0x2) only.
func parseProcNetARP(data []byte) []neighbour {
	var table []neighbour
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Scan() // the header
	for lines.Scan() {
		f := strings.Fields(lines.Text())
		if len(f) < 4 {
			continue
		}
		flags, err := strconv.ParseUint(f[2], 0, 32)
		if err != nil || flags&0x2 == 0 {
			continue
		}
		addr, err := netip.ParseAddr(f[0])
		mac, macErr := net.ParseMAC(f[3])
		if err == nil && macErr == nil {
			table = append(table, neighbour{addr: addr, mac: mac})
		}
	}
	return table
}
