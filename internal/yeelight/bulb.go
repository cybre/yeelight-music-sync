package yeelight

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// trackedProps are the properties fetched with get_prop after connecting.
// Later changes arrive as "props" notifications, so no polling is needed.
var trackedProps = []string{"power", "name"}

// Bulb is a light reached over its TCP control channel (spec §4). One reader
// goroutine owns the connection's input and routes each RESULT to the caller
// waiting on its id, so concurrent commands and late or unexpected responses
// cannot be mismatched.
type Bulb struct {
	*bulbInfo
	timeout time.Duration
	locator *locator // finds a light known by its hardware address

	conn       net.Conn
	readerDone chan struct{}
	closing    atomic.Bool
	nextID     atomic.Int64

	pendingMu sync.Mutex
	pending   map[int]chan commandResult
}

func newBulb(info *bulbInfo) *Bulb {
	return &Bulb{bulbInfo: info, timeout: commandTimeout, locator: newLocator()}
}

// Connect opens the control connection and reads the bulb's current state. A
// bulb given by its hardware address is looked up first (see dial).
func (b *Bulb) Connect(ctx context.Context) error {
	if b.conn != nil {
		return eris.New("bulb is already connected")
	}

	conn, err := b.dial(ctx)
	if err != nil {
		return err
	}

	b.conn = conn
	b.closing.Store(false)
	b.pending = make(map[int]chan commandResult)
	b.readerDone = make(chan struct{})
	go b.readLoop()

	if err := b.refreshProperties(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("failed to read bulb properties", slog.String("addr", b.Addr().String()), utils.ErrAttr(err))
	}

	return nil
}

// dial opens a TCP connection to the light's control port. A light known by
// its hardware address is tried where it was last reached, and looked up
// again (see locator) if it isn't known there yet, doesn't answer, or another
// device now has that address: the router may have moved it.
func (b *Bulb) dial(ctx context.Context) (net.Conn, error) {
	addr := b.Addr()
	if b.mac == nil {
		return dialBulb(ctx, addr)
	}

	port := uint16(defaultBulbPort)
	if addr.IsValid() {
		port = addr.Port()
		conn, err := dialBulb(ctx, addr)
		if ctx.Err() != nil {
			return conn, err
		}
		if err == nil {
			if !b.locator.heldByAnother(addr.Addr(), b.mac) {
				return conn, nil
			}
			_ = conn.Close() // another device has the light's old address
		}
	}

	conn, found, err := b.locator.locate(ctx, b.mac, port)
	if err != nil {
		return nil, eris.Wrapf(err, "find bulb %s", b.mac)
	}
	if found != addr.Addr() {
		addr = netip.AddrPortFrom(found, port)
		b.setAddr(addr)
		slog.Info("found the bulb by its hardware address", slog.String("mac", b.mac.String()), slog.String("addr", addr.String()))
	}
	return conn, nil
}

func dialBulb(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr.String())
	return conn, eris.Wrapf(err, "connect to bulb %s", addr)
}

// Disconnect closes the control connection and waits for the reader to stop.
// The bulb can be connected again afterwards. Commands must not be in flight.
func (b *Bulb) Disconnect() error {
	if b.conn == nil {
		return nil
	}
	b.closing.Store(true)
	err := b.conn.Close()
	<-b.readerDone
	b.conn = nil
	return err
}

// Connected reports whether the control connection is open.
func (b *Bulb) Connected() bool {
	return b.conn != nil
}

func (b *Bulb) TurnOn(ctx context.Context, effect Effect, duration int) error {
	return b.switchPower(ctx, PowerOn, effect, duration)
}

func (b *Bulb) TurnOff(ctx context.Context, effect Effect, duration int) error {
	return b.switchPower(ctx, PowerOff, effect, duration)
}

// Ping queries the bulb on its control connection and returns how long the
// reply took. Commands on both connections share the bulb's processing, so a
// slow reply means the bulb is falling behind.
func (b *Bulb) Ping(ctx context.Context) (time.Duration, error) {
	start := time.Now()
	if _, err := b.call(ctx, "get_prop", "power"); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

func (b *Bulb) switchPower(ctx context.Context, power PowerStatus, effect Effect, duration int) error {
	if _, err := b.call(ctx, "set_power", string(power), effect, duration); err != nil {
		return err
	}
	b.setPower(power)
	return nil
}

// EnableMusicMode asks the bulb to connect back to a local TCP listener and
// runs fn with a MusicModeBulb that streams commands over that socket without
// rate limits. Music mode ends when fn returns.
//
// The spec says closing the socket ends music mode, but on a Light Strip Pro
// (strip8, fw 21) that is unreliable: music mode can stay on, and the next
// set_music 1 then fails with "invalid params". So music mode is also switched
// off explicitly on exit, and a start that fails that way is retried once after
// switching it off.
func (b *Bulb) EnableMusicMode(ctx context.Context, fn func(context.Context, *MusicModeBulb) error) error {
	if b.conn == nil {
		return ErrNotConnected
	}

	local, ok := b.conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return eris.Errorf("unexpected local address type %T", b.conn.LocalAddr())
	}

	// Listen on the interface that already reaches the bulb; port 0 lets the OS pick a free port.
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: local.IP, Zone: local.Zone})
	if err != nil {
		return eris.Wrap(err, "start music mode listener")
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	start := func() error {
		_, err := b.call(ctx, "set_music", 1, local.IP.String(), port)
		return err
	}
	if err := start(); err != nil {
		if !isInvalidParams(err) {
			return eris.Wrap(err, "enable music mode")
		}
		// Most likely music mode was left on (by an earlier run or another app).
		slog.Info("music mode may still be on from an earlier session; resetting it",
			slog.String("addr", b.Addr().String()))
		b.disableMusicMode(ctx)
		if err := start(); err != nil {
			return eris.Wrap(err, "enable music mode")
		}
	}

	conn, err := acceptWithContext(ctx, ln, musicAcceptTimeout)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return eris.Wrapf(err, "bulb did not connect back to %s for music mode (is a firewall blocking incoming connections?)", ln.Addr())
	}
	defer func() {
		_ = conn.Close()
		b.disableMusicMode(ctx)
	}()

	// A small send buffer bounds how far behind the bulb can fall: if it
	// stalls, writes block within about half a second of commands instead
	// of queueing seconds of stale colours, so the newest colour wins.
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.SetWriteBuffer(musicSendBuffer); err != nil {
			slog.Warn("could not shrink music mode send buffer", utils.ErrAttr(err))
		}
	}

	// Keep the bulb's radio awake for as long as music mode lasts, so
	// commands arrive when they are sent (see keepRadioAwake).
	awake, stopAwake := context.WithCancel(ctx)
	defer stopAwake()
	go keepRadioAwake(awake, netip.AddrPortFrom(b.Addr().Addr(), discardPort), radioWakeInterval)

	return fn(ctx, newMusicModeBulb(conn, b.musicColorStyle()))
}

// disableMusicMode sends set_music 0, best effort. It still runs after ctx is
// cancelled (shutdown), but waits at most musicStopTimeout. "invalid params"
// means music mode was already off and is not reported.
func (b *Bulb) disableMusicMode(ctx context.Context) {
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), musicStopTimeout)
	defer cancel()

	_, err := b.call(stopCtx, "set_music", 0)
	switch {
	case err == nil:
		slog.Debug("music mode disabled", slog.String("addr", b.Addr().String()))
	case isInvalidParams(err):
		slog.Debug("music mode was already off", slog.String("addr", b.Addr().String()))
	default:
		slog.Warn("failed to disable music mode", slog.String("addr", b.Addr().String()), utils.ErrAttr(err))
	}
}

// errCodeInvalidParams is the error code the bulb returns for set_music when
// music mode is already in the requested state (observed on strip8, fw 21).
const errCodeInvalidParams = -5001

func isInvalidParams(err error) bool {
	var cmdErr *commandError
	return errors.As(err, &cmdErr) && cmdErr.Code == errCodeInvalidParams
}

// musicColorStyle picks how colour updates are sent in music mode. set_hsv and
// set_bright with "sudden" apply instantly, so they are preferred. They are
// standard methods of colour bulbs, so they are also used when the support
// list is unknown (bulb given by address rather than discovered).
func (b *Bulb) musicColorStyle() colorStyle {
	hsv, known := b.supports("set_hsv")
	bright, _ := b.supports("set_bright")
	if !known || (hsv && bright) {
		return styleSudden
	}
	if scene, _ := b.supports("set_scene"); scene {
		return styleScene
	}
	return styleFlow
}

func acceptWithContext(ctx context.Context, ln *net.TCPListener, timeout time.Duration) (net.Conn, error) {
	if err := ln.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = ln.SetDeadline(time.Now()) })
	defer stop()

	conn, err := ln.Accept()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return conn, nil
}

func (b *Bulb) refreshProperties(ctx context.Context) error {
	params := make([]any, len(trackedProps))
	for i, p := range trackedProps {
		params[i] = p
	}

	values, err := b.call(ctx, "get_prop", params...)
	if err != nil {
		return err
	}

	for i, value := range values {
		if i < len(trackedProps) {
			b.setProp(trackedProps[i], value)
		}
	}
	return nil
}

// call sends a command and waits for the RESULT carrying the same id.
func (b *Bulb) call(ctx context.Context, method string, params ...any) ([]string, error) {
	if b.conn == nil {
		return nil, ErrNotConnected
	}
	if supported, _ := b.supports(method); !supported {
		return nil, eris.Wrapf(ErrUnsupported, "%s", method)
	}
	if params == nil {
		params = []any{} // the spec requires an array, never null
	}

	id := int(b.nextID.Add(1))
	payload, err := command{ID: id, Method: method, Params: params}.encode()
	if err != nil {
		return nil, err
	}

	ch := make(chan commandResult, 1)
	b.pendingMu.Lock()
	b.pending[id] = ch
	b.pendingMu.Unlock()
	defer func() {
		b.pendingMu.Lock()
		delete(b.pending, id)
		b.pendingMu.Unlock()
	}()

	slog.Debug("sending command", slog.String("addr", b.Addr().String()), slog.String("command", string(bytes.TrimSpace(payload))))
	if _, err := b.conn.Write(payload); err != nil {
		return nil, eris.Wrapf(err, "send %s", method)
	}

	timer := time.NewTimer(b.timeout)
	defer timer.Stop()

	select {
	case res := <-ch:
		if res.err != nil {
			return nil, eris.Wrapf(res.err, "%s %v", method, params)
		}
		return res.values, nil
	case <-timer.C:
		return nil, eris.Errorf("%s: no response within %s", method, b.timeout)
	case <-ctx.Done():
		return nil, eris.Wrapf(ctx.Err(), "%s", method)
	case <-b.readerDone:
		return nil, eris.Wrapf(ErrConnectionClosed, "%s", method)
	}
}

func (b *Bulb) readLoop() {
	defer close(b.readerDone)

	// Messages are CRLF-terminated JSON lines; ScanLines strips the CR.
	scanner := bufio.NewScanner(b.conn)
	for scanner.Scan() {
		b.handleLine(scanner.Bytes())
	}

	if b.closing.Load() {
		return
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
		slog.Error("failed to read from bulb", slog.String("addr", b.Addr().String()), utils.ErrAttr(err))
		return
	}
	slog.Warn("bulb closed the control connection", slog.String("addr", b.Addr().String()))
}

func (b *Bulb) handleLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}

	slog.Debug("received from bulb", slog.String("addr", b.Addr().String()), slog.String("message", string(line)))

	var msg message
	if err := json.Unmarshal(line, &msg); err != nil {
		slog.Warn("failed to decode bulb message",
			slog.String("addr", b.Addr().String()),
			slog.String("message", string(line)),
			utils.ErrAttr(err),
		)
		return
	}

	switch {
	case msg.ID != nil:
		b.deliver(*msg.ID, msg)
	case msg.Method == "props":
		for key, value := range msg.Params {
			b.setProp(key, propString(value))
		}
	}
}

// deliver hands a RESULT to the caller waiting on id. Results nobody waits for
// (the caller timed out or was cancelled) are dropped, never blocking the reader.
func (b *Bulb) deliver(id int, msg message) {
	b.pendingMu.Lock()
	ch, ok := b.pending[id]
	b.pendingMu.Unlock()
	if !ok {
		slog.Debug("dropping result for unknown command", slog.String("addr", b.Addr().String()), slog.Int("id", id))
		return
	}

	var res commandResult
	if msg.Error != nil {
		res.err = msg.Error
	} else {
		res.values = make([]string, len(msg.Result))
		for i, v := range msg.Result {
			res.values[i] = propString(v)
		}
	}

	select {
	case ch <- res:
	default: // duplicate result for the same id
	}
}
