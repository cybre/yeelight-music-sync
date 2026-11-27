//go:build live

package yeelight

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestLocateLive finds a real light on the local network by its hardware
// address, through the system's own neighbour table (and a sweep if needed):
//
//	LIGHT_MAC=aa:bb:cc:dd:ee:ff go test -tags live -run Live -v ./internal/yeelight/
func TestLocateLive(t *testing.T) {
	mac, err := net.ParseMAC(os.Getenv("LIGHT_MAC"))
	if err != nil {
		t.Skip("set LIGHT_MAC to the light's hardware address")
	}
	table, err := neighbourTable()
	require.NoError(t, err)
	t.Logf("neighbour table: %d entries", len(table))

	start := time.Now()
	conn, addr, err := newLocator().locate(context.Background(), mac, defaultBulbPort)
	require.NoError(t, err)
	conn.Close()
	t.Logf("found %s at %s in %s", mac, addr, time.Since(start).Round(time.Millisecond))
}
