package yeelight

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// searchMessage is the SSDP-like search request (spec §3.1). Every line,
// including the last, must end in CRLF with no leading whitespace, or the
// bulb silently drops it.
const searchMessage = "M-SEARCH * HTTP/1.1\r\n" +
	"HOST: 239.255.255.250:1982\r\n" +
	"MAN: \"ssdp:discover\"\r\n" +
	"ST: wifi_bulb\r\n"

// Discover multicasts a search request and collects the bulbs that answer.
// The request is sent again every discoveryResend, because UDP multicast is
// easily lost on Wi-Fi and a dozing bulb may miss one. It returns
// discoverySettle after the first answer (time for other bulbs to reply), or
// when discoveryTimeout (or ctx) expires. Bulbs answering more than once are
// reported once.
func Discover(ctx context.Context) ([]*Bulb, error) {
	group, err := net.ResolveUDPAddr("udp4", ssdpAddress)
	if err != nil {
		return nil, eris.Wrap(err, "resolve SSDP address")
	}
	return discover(ctx, group, discoveryTimeout, discoveryResend, discoverySettle)
}

func discover(ctx context.Context, target *net.UDPAddr, timeout, resend, settle time.Duration) ([]*Bulb, error) {
	// Bulbs reply by unicast to the request's source IP and port, so listen on
	// an ephemeral port rather than on the multicast group.
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, eris.Wrap(err, "open discovery socket")
	}
	defer conn.Close()

	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()

	var bulbs []*Bulb
	seen := make(map[string]bool)
	buf := make([]byte, 4096)
	var nextSend time.Time
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		now := time.Now()
		if !now.Before(deadline) {
			return bulbs, nil
		}
		if !now.Before(nextSend) {
			if _, err := conn.WriteToUDP([]byte(searchMessage), target); err != nil {
				return nil, eris.Wrap(err, "send discovery request")
			}
			nextSend = now.Add(resend)
		}
		// Wake up for the next resend or the end of the window. A cancellation
		// that races with this is noticed by the next resend at the latest.
		if err := conn.SetReadDeadline(minTime(nextSend, deadline)); err != nil {
			return nil, eris.Wrap(err, "set discovery deadline")
		}

		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, eris.Wrap(err, "read discovery response")
		}

		info, err := parseDiscoveryResponse(string(buf[:n]))
		if err != nil {
			slog.Debug("ignoring discovery packet", slog.String("from", from.String()), utils.ErrAttr(err))
			continue
		}

		key := info.id
		if key == "" {
			key = info.addr.String()
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		bulbs = append(bulbs, newBulb(info))
		if len(bulbs) == 1 {
			deadline = minTime(deadline, time.Now().Add(settle))
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// parseDiscoveryResponse parses a search response or advertisement (spec §3).
// Header names are case-insensitive; the yeelight:// Location is required.
func parseDiscoveryResponse(payload string) (*bulbInfo, error) {
	info := &bulbInfo{}
	var location string

	for _, line := range strings.Split(payload, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue // start line or blank line
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)

		if key == "location" {
			location = value
			continue
		}
		info.setProp(key, value)
	}

	hostPort, ok := strings.CutPrefix(location, "yeelight://")
	if !ok {
		return nil, eris.Errorf("missing or invalid Location %q", location)
	}
	addr, err := netip.ParseAddrPort(hostPort)
	if err != nil {
		return nil, eris.Wrapf(err, "parse Location %q", location)
	}
	info.addr = addr

	return info, nil
}
