package yeelight

import (
	"os"

	"github.com/rotisserie/eris"
)

// neighbourTable reads the IPv4 neighbour (ARP) table.
func neighbourTable() ([]neighbour, error) {
	data, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return nil, eris.Wrap(err, "read the neighbour table")
	}
	return parseProcNetARP(data), nil
}
