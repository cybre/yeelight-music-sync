//go:build !linux

package yeelight

import "github.com/rotisserie/eris"

// neighbourTable isn't read on this platform. (On macOS "arp -an" run from a
// Go program comes back empty, as Local Network privacy hides the table.)
func neighbourTable() ([]neighbour, error) {
	return nil, eris.New("finding a light by its hardware address is supported on Linux only; pass its IP address")
}
