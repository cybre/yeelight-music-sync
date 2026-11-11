package yeelight

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBulb is the device side of a control connection, scripted by the test goroutine.
type fakeBulb struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func (f *fakeBulb) next() command {
	f.t.Helper()
	require.NoError(f.t, f.conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	line, err := f.r.ReadString('\n')
	require.NoError(f.t, err)
	require.True(f.t, strings.HasSuffix(line, "\r\n"), "command must end in CRLF: %q", line)

	var cmd command
	require.NoError(f.t, json.Unmarshal([]byte(line), &cmd))
	return cmd
}

func (f *fakeBulb) send(lines ...string) {
	f.t.Helper()
	var sb strings.Builder
	for _, l := range lines {
		sb.WriteString(l + "\r\n")
	}
	_, err := f.conn.Write([]byte(sb.String()))
	require.NoError(f.t, err)
}

func ok(id int) string { return fmt.Sprintf(`{"id":%d, "result":["ok"]}`, id) }

// connectFake starts a fake bulb on loopback, connects a Bulb to it and
// answers the initial get_prop.
func connectFake(t *testing.T, support []string) (*Bulb, *fakeBulb) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()

	b := newBulb(&bulbInfo{addr: netip.MustParseAddrPort(ln.Addr().String()), support: support})
	connected := make(chan error, 1)
	go func() { connected <- b.Connect(context.Background()) }()

	conn := <-accepted
	t.Cleanup(func() { conn.Close() })
	fake := &fakeBulb{t: t, conn: conn, r: bufio.NewReader(conn)}

	cmd := fake.next()
	require.Equal(t, "get_prop", cmd.Method)
	require.Equal(t, []any{"power", "name"}, cmd.Params)
	fake.send(fmt.Sprintf(`{"id":%d, "result":["on","strip"]}`, cmd.ID))

	require.NoError(t, <-connected)
	t.Cleanup(func() { _ = b.Disconnect() })
	return b, fake
}

func TestConnectReadsProperties(t *testing.T) {
	b, _ := connectFake(t, nil)
	assert.Equal(t, PowerOn, b.Power())
	assert.Equal(t, "strip", b.Name())
}

func TestCallMatchesResultsByID(t *testing.T) {
	b, fake := connectFake(t, nil)

	type reply struct {
		values []string
		err    error
	}
	first, second := make(chan reply, 1), make(chan reply, 1)
	go func() { v, err := b.call(context.Background(), "get_prop", "bright"); first <- reply{v, err} }()
	cmd1 := fake.next()
	go func() { v, err := b.call(context.Background(), "get_prop", "ct"); second <- reply{v, err} }()
	cmd2 := fake.next()

	// A result nobody asked for, then the two results in reverse order.
	fake.send(
		`{"id":999, "result":["stray"]}`,
		fmt.Sprintf(`{"id":%d, "result":["4000"]}`, cmd2.ID),
		fmt.Sprintf(`{"id":%d, "result":["80"]}`, cmd1.ID),
	)

	r1, r2 := <-first, <-second
	require.NoError(t, r1.err)
	require.NoError(t, r2.err)
	assert.Equal(t, []string{"80"}, r1.values)
	assert.Equal(t, []string{"4000"}, r2.values)
}

func TestCallReturnsBulbError(t *testing.T) {
	b, fake := connectFake(t, nil)

	done := make(chan error, 1)
	go func() { done <- b.TurnOn(context.Background(), Smooth, 100) }()
	cmd := fake.next()
	assert.Equal(t, "set_power", cmd.Method)
	assert.Equal(t, []any{"on", "smooth", float64(100)}, cmd.Params)
	fake.send(fmt.Sprintf(`{"id":%d, "error":{"code":-1, "message":"unsupported method"}}`, cmd.ID))

	err := <-done
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported method")
}

func TestLateResultDoesNotBlockReader(t *testing.T) {
	b, fake := connectFake(t, nil)
	b.timeout = 50 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- b.TurnOff(context.Background(), Sudden, 0) }()
	late := fake.next()
	require.ErrorContains(t, <-done, "no response")

	// The late result arrives after the caller gave up; the next call must still work.
	b.timeout = time.Second
	fake.send(ok(late.ID))
	go func() { done <- b.TurnOn(context.Background(), Sudden, 0) }()
	cmd := fake.next()
	fake.send(ok(cmd.ID))
	require.NoError(t, <-done)
	assert.Equal(t, PowerOn, b.Power())
}

func TestNotificationsUpdateState(t *testing.T) {
	b, fake := connectFake(t, nil)

	done := make(chan error, 1)
	go func() { _, err := b.call(context.Background(), "get_prop", "bright"); done <- err }()
	cmd := fake.next()
	// The reader handles lines in order, so once the result is delivered the
	// notifications before it have been applied. Values are strings per spec;
	// a numeric value must not break decoding.
	fake.send(
		`{"method":"props","params":{"power":"off","name":"desk"}}`,
		`{"method":"props","params":{"bright":10}}`,
		fmt.Sprintf(`{"id":%d, "result":["10"]}`, cmd.ID),
	)
	require.NoError(t, <-done)

	assert.Equal(t, PowerOff, b.Power())
	assert.Equal(t, "desk", b.Name())
}

func TestResultSplitAcrossReads(t *testing.T) {
	b, fake := connectFake(t, nil)

	done := make(chan error, 1)
	go func() { done <- b.TurnOn(context.Background(), Sudden, 0) }()
	cmd := fake.next()

	msg := ok(cmd.ID) + "\r\n"
	_, err := fake.conn.Write([]byte(msg[:7]))
	require.NoError(t, err)
	time.Sleep(20 * time.Millisecond)
	_, err = fake.conn.Write([]byte(msg[7:]))
	require.NoError(t, err)

	require.NoError(t, <-done)
}

func TestCallFailsWhenConnectionCloses(t *testing.T) {
	b, fake := connectFake(t, nil)

	done := make(chan error, 1)
	go func() { done <- b.TurnOn(context.Background(), Sudden, 0) }()
	fake.next()
	require.NoError(t, fake.conn.Close())

	assert.ErrorIs(t, <-done, ErrConnectionClosed)
}

func TestUnsupportedMethodIsNotSent(t *testing.T) {
	b, _ := connectFake(t, []string{"get_prop", "set_power"})

	err := b.EnableMusicMode(context.Background(), func(context.Context, *MusicModeBulb) error {
		t.Fatal("callback must not run")
		return nil
	})
	assert.ErrorIs(t, err, ErrUnsupported)
}

func TestEnableMusicModeStreamsOverConnectBackSocket(t *testing.T) {
	b, fake := connectFake(t, []string{"get_prop", "set_power", "set_music", "set_scene"})

	done := make(chan error, 1)
	go func() {
		done <- b.EnableMusicMode(context.Background(), func(ctx context.Context, m *MusicModeBulb) error {
			return m.SetHSV(ctx, 120, 80, 55)
		})
	}()

	cmd := fake.next()
	assert.Equal(t, "set_music", cmd.Method)
	require.Len(t, cmd.Params, 3)
	assert.Equal(t, float64(1), cmd.Params[0])
	host, port := cmd.Params[1].(string), int(cmd.Params[2].(float64))
	fake.send(ok(cmd.ID))

	conn, err := net.Dial("tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	require.NoError(t, err)
	defer conn.Close()

	// On return, music mode is switched off explicitly as well.
	stop := fake.next()
	assert.Equal(t, "set_music", stop.Method)
	assert.Equal(t, []any{float64(0)}, stop.Params)
	fake.send(ok(stop.ID))
	require.NoError(t, <-done)

	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":1,"method":"set_scene","params":["hsv",120,80,55]}`, strings.TrimSpace(line))

	// Returning from the callback also closes the socket.
	_, err = r.ReadString('\n')
	assert.Error(t, err)
}

func invalidParams(id int) string {
	return fmt.Sprintf(`{"id":%d, "error":{"code":-5001, "message":"invalid params"}}`, id)
}

func TestEnableMusicModeRecoversWhenLeftOn(t *testing.T) {
	b, fake := connectFake(t, nil)

	ran := false
	done := make(chan error, 1)
	go func() {
		done <- b.EnableMusicMode(context.Background(), func(context.Context, *MusicModeBulb) error {
			ran = true
			return nil
		})
	}()

	// Music mode was left on: the first start is rejected.
	first := fake.next()
	require.Equal(t, "set_music", first.Method)
	fake.send(invalidParams(first.ID))

	// The client switches it off and starts again.
	reset := fake.next()
	assert.Equal(t, []any{float64(0)}, reset.Params)
	fake.send(ok(reset.ID))

	retry := fake.next()
	require.Equal(t, "set_music", retry.Method)
	require.Len(t, retry.Params, 3)
	fake.send(ok(retry.ID))
	conn, err := net.Dial("tcp", net.JoinHostPort(retry.Params[1].(string), fmt.Sprint(int(retry.Params[2].(float64)))))
	require.NoError(t, err)
	defer conn.Close()

	// On exit, "invalid params" means music mode already ended with the socket: not an error.
	stop := fake.next()
	assert.Equal(t, []any{float64(0)}, stop.Params)
	fake.send(invalidParams(stop.ID))

	require.NoError(t, <-done)
	assert.True(t, ran)
}

func TestEnableMusicModeReportsPersistentFailure(t *testing.T) {
	b, fake := connectFake(t, nil)

	done := make(chan error, 1)
	go func() {
		done <- b.EnableMusicMode(context.Background(), func(context.Context, *MusicModeBulb) error {
			t.Error("callback must not run")
			return nil
		})
	}()

	first := fake.next()
	fake.send(invalidParams(first.ID))
	reset := fake.next()
	fake.send(ok(reset.ID))
	retry := fake.next()
	fake.send(invalidParams(retry.ID))

	err := <-done
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid params")
}

func TestEnableMusicModeHonoursCancellationWhileWaiting(t *testing.T) {
	b, fake := connectFake(t, nil)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- b.EnableMusicMode(ctx, func(context.Context, *MusicModeBulb) error { return nil })
	}()

	cmd := fake.next()
	fake.send(ok(cmd.ID)) // acknowledge, but never connect back
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	cancel()

	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
		assert.Less(t, time.Since(start), time.Second)
	case <-time.After(musicAcceptTimeout):
		t.Fatal("EnableMusicMode ignored cancellation while waiting for the bulb")
	}
}

func TestMusicModeColorFlowFallback(t *testing.T) {
	m := newMusicModeBulb(nil, styleFlow)
	cmds, err := m.hsvCommands(0, 100, 30)
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, "start_cf", cmds[0].Method)
	// Pure red; the flow step uses the spec's 50 ms minimum duration.
	assert.Equal(t, []any{1, 1, "50,1,16711680,30"}, cmds[0].Params)
}

func methods(cmds []command) []string {
	out := []string{}
	for _, c := range cmds {
		out = append(out, c.Method)
	}
	return out
}

func TestMusicModeSuddenSendsOnlyChangedParts(t *testing.T) {
	m := newMusicModeBulb(nil, styleSudden)
	step := func(hue uint16, sat, bright uint8) []command {
		cmds, err := m.hsvCommands(hue, sat, bright)
		require.NoError(t, err)
		m.remember(hue, sat, bright) // as SetHSV does
		return cmds
	}

	first := step(315, 90, 40)
	assert.Equal(t, []string{"set_hsv", "set_bright"}, methods(first), "first update sets everything")
	assert.Equal(t, []any{uint16(315), uint8(90), Sudden, 0}, first[0].Params)
	assert.Equal(t, []any{uint8(40), Sudden, 0}, first[1].Params)

	assert.Equal(t, []string{"set_bright"}, methods(step(315, 90, 95)), "a beat flash only changes brightness")
	assert.Equal(t, []string{"set_hsv"}, methods(step(300, 90, 95)), "a hue shift only changes colour")
	assert.Empty(t, step(300, 90, 95), "nothing changed, nothing sent")
}

func TestMusicColorStylePrefersSuddenCommands(t *testing.T) {
	style := func(support []string) colorStyle {
		return newBulb(&bulbInfo{support: support}).musicColorStyle()
	}

	assert.Equal(t, styleSudden, style(nil), "unknown support: use the standard methods")
	assert.Equal(t, styleSudden, style([]string{"set_hsv", "set_bright", "set_scene"}))
	assert.Equal(t, styleScene, style([]string{"set_bright", "set_scene"}))
	assert.Equal(t, styleFlow, style([]string{"set_bright", "start_cf"}))
}

func TestCommandEncode(t *testing.T) {
	b, err := command{ID: 42, Method: "set_power", Params: []any{"on", "smooth", 500}}.encode()
	require.NoError(t, err)
	assert.Equal(t, `{"id":42,"method":"set_power","params":["on","smooth",500]}`+"\r\n", string(b))

	_, err = command{ID: 1, Method: "bad", Params: []any{make(chan int)}}.encode()
	assert.Error(t, err)
}

func TestPingTimesTheReply(t *testing.T) {
	b, fake := connectFake(t, nil)

	type result struct {
		rtt time.Duration
		err error
	}
	done := make(chan result, 1)
	go func() { rtt, err := b.Ping(context.Background()); done <- result{rtt, err} }()

	cmd := fake.next()
	assert.Equal(t, "get_prop", cmd.Method)
	assert.Equal(t, []any{"power"}, cmd.Params)
	time.Sleep(30 * time.Millisecond) // a busy bulb
	fake.send(fmt.Sprintf(`{"id":%d, "result":["on"]}`, cmd.ID))

	r := <-done
	require.NoError(t, r.err)
	assert.GreaterOrEqual(t, r.rtt, 30*time.Millisecond)
}

func TestPingFailsWhenTheBulbDoesNotAnswer(t *testing.T) {
	b, fake := connectFake(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	go fake.next() // read the query, never answer
	_, err := b.Ping(ctx)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestMusicModeKeepAliveResendsBrightness(t *testing.T) {
	client, bulbSide := net.Pipe()
	defer client.Close()
	defer bulbSide.Close()
	lines := make(chan string, 10)
	go func() {
		r := bufio.NewReader(bulbSide)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			lines <- strings.TrimSpace(line)
		}
	}()
	m := newMusicModeBulb(client, styleSudden)
	ctx := context.Background()

	require.NoError(t, m.KeepAlive(ctx))
	select {
	case l := <-lines:
		t.Fatalf("keep-alive before any colour sent %q", l)
	case <-time.After(50 * time.Millisecond):
	}

	require.NoError(t, m.SetHSV(ctx, 315, 90, 40))
	<-lines // set_hsv
	<-lines // set_bright
	require.NoError(t, m.KeepAlive(ctx))
	assert.JSONEq(t, `{"id":3,"method":"set_bright","params":[40,"sudden",0]}`, <-lines)
}

func TestBulbCanReconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	// A fake bulb that accepts connections and answers get_prop on each.
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					var cmd command
					if json.Unmarshal([]byte(line), &cmd) == nil {
						fmt.Fprintf(c, `{"id":%d, "result":["on",""]}`+"\r\n", cmd.ID)
					}
				}
			}(conn)
		}
	}()

	b := newBulb(&bulbInfo{addr: netip.MustParseAddrPort(ln.Addr().String())})
	require.NoError(t, b.Connect(context.Background()))
	assert.True(t, b.Connected())
	require.NoError(t, b.Disconnect())
	assert.False(t, b.Connected())

	require.NoError(t, b.Connect(context.Background()), "a disconnected bulb can connect again")
	_, err = b.Ping(context.Background())
	require.NoError(t, err)
	require.NoError(t, b.Disconnect())
}
