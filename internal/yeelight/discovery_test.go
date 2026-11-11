package yeelight

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeResponder answers search requests on loopback like a bulb would, but
// ignores the first `ignore` requests (as if they were lost on Wi-Fi).
func fakeResponder(t *testing.T, ignore int) (*net.UDPAddr, *atomic.Int32) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	var requests atomic.Int32
	go func() {
		buf := make([]byte, 1024)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if !strings.HasPrefix(string(buf[:n]), "M-SEARCH") {
				continue
			}
			if int(requests.Add(1)) <= ignore {
				continue
			}
			_, _ = conn.WriteToUDP([]byte(specResponse), from)
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr), &requests
}

func TestDiscoverResendsUntilABulbAnswers(t *testing.T) {
	addr, requests := fakeResponder(t, 2)

	bulbs, err := discover(context.Background(), addr, 800*time.Millisecond, 150*time.Millisecond, time.Second)
	require.NoError(t, err)

	require.Len(t, bulbs, 1, "the bulb only answered the third search")
	assert.Equal(t, "0x000000000015243f", bulbs[0].ID())
	assert.GreaterOrEqual(t, int(requests.Load()), 3)
}

func TestDiscoverReportsEachBulbOnce(t *testing.T) {
	addr, requests := fakeResponder(t, 0) // answers every resend

	bulbs, err := discover(context.Background(), addr, 600*time.Millisecond, 100*time.Millisecond, time.Second)
	require.NoError(t, err)

	assert.Len(t, bulbs, 1)
	assert.Greater(t, int(requests.Load()), 1)
}

func TestDiscoverStopsWhenCancelled(t *testing.T) {
	addr, _ := fakeResponder(t, 1000) // never answers
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	start := time.Now()
	_, err := discover(ctx, addr, 5*time.Second, 200*time.Millisecond, time.Second)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(start), time.Second)
}

// specResponse is the search response example from spec §3.1.
var specResponse = strings.Join([]string{
	"HTTP/1.1 200 OK",
	"Cache-Control: max-age=3600",
	"Date: ",
	"Ext: ",
	"Location: yeelight://192.168.1.239:55443",
	"Server: POSIX UPnP/1.0 YGLC/1",
	"id: 0x000000000015243f",
	"model: color",
	"fw_ver: 18",
	"support: get_prop set_default set_power toggle set_bright start_cf stop_cf set_scene cron_add cron_get cron_del set_ct_abx set_rgb",
	"power: on",
	"bright: 100",
	"color_mode: 2",
	"ct: 4000",
	"rgb: 16711680",
	"hue: 100",
	"sat: 35",
	"name: my_bulb",
	"",
}, "\r\n")

func TestParseDiscoveryResponse(t *testing.T) {
	info, err := parseDiscoveryResponse(specResponse)
	require.NoError(t, err)

	assert.Equal(t, "192.168.1.239:55443", info.Addr().String())
	assert.Equal(t, "0x000000000015243f", info.ID())
	assert.Equal(t, "color", info.Model())
	assert.Equal(t, "18", info.FirmwareVersion())
	assert.Equal(t, PowerOn, info.Power())
	assert.Equal(t, "my_bulb", info.Name())

	supported, known := info.supports("set_scene")
	assert.True(t, known)
	assert.True(t, supported)
	supported, _ = info.supports("set_music")
	assert.False(t, supported)
}

func TestParseDiscoveryResponseHeadersAreCaseInsensitive(t *testing.T) {
	info, err := parseDiscoveryResponse("HTTP/1.1 200 OK\r\nLOCATION: yeelight://10.0.0.5:55443\r\nID: 0xabc\r\nMODEL: stripe\r\n")
	require.NoError(t, err)
	assert.Equal(t, "10.0.0.5:55443", info.Addr().String())
	assert.Equal(t, "0xabc", info.ID())
	assert.Equal(t, "stripe", info.Model())
}

func TestParseDiscoveryResponseRequiresLocation(t *testing.T) {
	// Our own M-SEARCH, or any non-Yeelight packet, has no yeelight:// Location.
	_, err := parseDiscoveryResponse(searchMessage)
	assert.Error(t, err)

	_, err = parseDiscoveryResponse("HTTP/1.1 200 OK\r\nid: 0x1\r\nLocation: http://10.0.0.5/\r\n")
	assert.Error(t, err)
}

func TestSearchMessageFollowsSpec(t *testing.T) {
	for _, line := range strings.Split(strings.TrimSuffix(searchMessage, "\r\n"), "\r\n") {
		assert.Equal(t, strings.TrimSpace(line), line, "no leading/trailing whitespace allowed")
	}
	assert.True(t, strings.HasPrefix(searchMessage, "M-SEARCH * HTTP/1.1\r\n"))
	assert.Contains(t, searchMessage, "MAN: \"ssdp:discover\"\r\n")
	assert.Contains(t, searchMessage, "ST: wifi_bulb\r\n")
}

func TestDiscoverReturnsSoonAfterTheFirstAnswer(t *testing.T) {
	addr, _ := fakeResponder(t, 0)

	start := time.Now()
	bulbs, err := discover(context.Background(), addr, 5*time.Second, time.Second, 200*time.Millisecond)
	require.NoError(t, err)

	assert.Len(t, bulbs, 1)
	assert.Less(t, time.Since(start), time.Second, "should not wait out the full timeout once a bulb answered")
}
