package yeelight

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"time"

	"github.com/crazy3lf/colorconv"
	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// minFlowStepDuration is the shortest duration the spec allows for a start_cf step.
const minFlowStepDuration = 50

// colorStyle is how a MusicModeBulb expresses a colour change.
type colorStyle int

const (
	// styleSudden sends set_hsv and set_bright with the "sudden" effect, each
	// only when its part changed. Both apply instantly: on a Light Strip Pro
	// (strip8, fw 21) brightness flips stayed distinct up to 40 per second.
	styleSudden colorStyle = iota
	// styleScene sends one set_scene "hsv". It sets everything in one command,
	// but the strip fades into each change, which blurs fast flashes.
	styleScene
	// styleFlow sends a one-step colour flow (start_cf), for bulbs with neither.
	styleFlow
)

// MusicModeBulb streams commands over the socket the bulb opened in music
// mode. The bulb sends no responses on it and applies no rate limit, so a nil
// error only means the command was written. It is not safe for concurrent use.
type MusicModeBulb struct {
	conn   net.Conn
	style  colorStyle
	nextID int

	// Last colour sent: styleSudden sends only the parts that changed, and
	// KeepAlive resends the brightness.
	sent       bool
	hue, sat   int
	brightness int

	widestWindow int // the widest receive window the bulb has advertised
}

func newMusicModeBulb(conn net.Conn, style colorStyle) *MusicModeBulb {
	return &MusicModeBulb{conn: conn, style: style}
}

// SetHSV sets hue (0-359), saturation (0-100) and brightness (1-100).
func (m *MusicModeBulb) SetHSV(ctx context.Context, hue uint16, saturation, brightness uint8) error {
	cmds, err := m.hsvCommands(hue, saturation, brightness)
	if err != nil {
		return err
	}
	if err := m.write(ctx, cmds); err != nil {
		// Unknown what reached the bulb: send everything next time.
		m.sent = false
		return err
	}
	m.remember(hue, saturation, brightness)
	return nil
}

func (m *MusicModeBulb) remember(hue uint16, saturation, brightness uint8) {
	m.sent, m.hue, m.sat, m.brightness = true, int(hue), int(saturation), int(brightness)
}

// KeepAlive resends the current brightness, which leaves the light as it is.
// Sending something regularly during quiet passages keeps the bulb's Wi-Fi
// from dozing and then choking on the burst when the music returns. Before
// the first colour it does nothing.
func (m *MusicModeBulb) KeepAlive(ctx context.Context) error {
	if !m.sent {
		return nil
	}
	return m.write(ctx, []command{m.command("set_bright", m.brightness, Sudden, 0)})
}

// Backlog is how much of what was sent in music mode the bulb has yet to
// take in. The bulb applies commands strictly in order and never skips any,
// so whatever is backed up delays every colour sent after it.
type Backlog struct {
	// InFlight is the bytes written that the bulb has not acknowledged yet:
	// on their way, or held up because the bulb's Wi-Fi is slow or asleep.
	InFlight int
	// Unread is roughly how many bytes the bulb has received but not read,
	// going by how far its receive window has closed; 0 while it keeps up.
	Unread int
	// RTT is the connection's smoothed round-trip time, 0 if unknown.
	RTT time.Duration
}

// Backlog reports how far behind the bulb is. ok is false when the operating
// system can't tell (see readSockState).
func (m *MusicModeBulb) Backlog() (b Backlog, ok bool) {
	state, ok := readSockState(m.conn)
	if !ok {
		return b, false
	}
	m.widestWindow = max(m.widestWindow, state.window)
	b = Backlog{InFlight: state.queued, RTT: state.rtt}
	// A bulb that keeps up still advertises a window somewhat short of its
	// widest: it only announces the window reopening a quarter at a time
	// (lwIP), and the newest bytes are unread at the moment it acknowledges
	// them. Anything below that is commands waiting.
	if state.window > 0 {
		b.Unread = max(0, m.widestWindow*3/4-windowSlack-state.window)
	}
	return b, true
}

// write sends cmds in one write. A bulb that stops reading fails the write
// after musicWriteTimeout instead of stalling the caller forever.
func (m *MusicModeBulb) write(ctx context.Context, cmds []command) error {
	if err := ctx.Err(); err != nil || len(cmds) == 0 {
		return err
	}
	var payload bytes.Buffer
	for _, cmd := range cmds {
		line, err := cmd.encode()
		if err != nil {
			return err
		}
		payload.Write(line)
	}
	if err := m.conn.SetWriteDeadline(time.Now().Add(musicWriteTimeout)); err != nil {
		return eris.Wrap(err, "set music mode write deadline")
	}
	if _, err := m.conn.Write(payload.Bytes()); err != nil {
		return eris.Wrap(err, "write to music mode connection")
	}
	return nil
}

func (m *MusicModeBulb) command(method string, params ...any) command {
	m.nextID++
	return command{ID: m.nextID, Method: method, Params: params}
}

// hsvCommands returns the commands for one colour update, comparing against
// the last colour sent. With styleSudden it returns only the parts that
// changed, or nothing if nothing changed.
func (m *MusicModeBulb) hsvCommands(hue uint16, saturation, brightness uint8) ([]command, error) {
	switch m.style {
	case styleSudden:
		var cmds []command
		if !m.sent || int(hue) != m.hue || int(saturation) != m.sat {
			cmds = append(cmds, m.command("set_hsv", hue, saturation, Sudden, 0))
		}
		if !m.sent || int(brightness) != m.brightness {
			cmds = append(cmds, m.command("set_bright", brightness, Sudden, 0))
		}
		return cmds, nil

	case styleScene:
		return []command{m.command("set_scene", "hsv", hue, saturation, brightness)}, nil

	default:
		// A one-step colour flow is the other single command that sets colour
		// and brightness together.
		r, g, b, err := colorconv.HSVToRGB(float64(hue), float64(saturation)/100, 1)
		if err != nil {
			return nil, eris.Wrap(err, "convert HSV to RGB")
		}
		expr := fmt.Sprintf("%d,1,%d,%d", minFlowStepDuration, utils.RGBToInt(r, g, b), brightness)
		// count 1, action 1: run the single step once and stay at the resulting state.
		return []command{m.command("start_cf", 1, 1, expr)}, nil
	}
}
