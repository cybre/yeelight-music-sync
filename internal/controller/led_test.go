package controller

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
)

func TestBeatsReachTheLightDespiteTheRateCap(t *testing.T) {
	sink := &fakeSink{started: make(chan struct{}, 10)}
	c := NewLEDController(slog.New(slog.NewTextHandler(io.Discard, nil)), nil, func() Options { o := DefaultOptions(); o.MaxRate = 1; return o }())
	startStream(t, c, sink)

	c.apply(tick, playing(0.9))
	<-sink.started
	c.apply(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick, o.Beat, o.BeatStrength = 1, true, 1 }))
	select {
	case <-sink.started:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("the beat waited for the rate cap")
	}
}

// startStream runs c.Stream to sink until the test ends or the returned
// function is called, which waits for it to stop.
func startStream(t *testing.T, c *LEDController, sink ColorSink) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.Stream(ctx, sink)
	}()
	require.Eventually(t, func() bool { return c.writer.Load() != nil }, time.Second, time.Millisecond)
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func TestWaitForIdle(t *testing.T) {
	c := NewLEDController(slog.New(slog.NewTextHandler(io.Discard, nil)), nil, DefaultOptions())
	c.idleAfter = 200 * time.Millisecond
	require.True(t, c.Idle(), "idle until something is heard")
	require.True(t, c.WaitForIdle(context.Background()))

	c.apply(tick, playing(0.9))
	require.False(t, c.Idle())
	idle := make(chan bool, 1)
	go func() { idle <- c.WaitForIdle(context.Background()) }()

	// Music for longer than idleAfter: the wait goes on.
	for end := time.Now().Add(400 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		c.apply(tick, playing(0.9))
	}
	assert.False(t, c.Idle())
	select {
	case <-idle:
		t.Fatal("idle while music played")
	default:
	}

	// Then silence: it ends once idleAfter has passed, and not before.
	silent := time.Now()
	c.apply(tick, patterns.Output{})
	select {
	case ok := <-idle:
		assert.True(t, ok)
		assert.GreaterOrEqual(t, time.Since(silent), 150*time.Millisecond)
	case <-time.After(time.Second):
		t.Fatal("never idle with nothing playing")
	}
	assert.True(t, c.Idle())

	// While music plays, a cancelled wait gives up.
	c.apply(tick, playing(0.9))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.False(t, c.WaitForIdle(ctx))
}

func TestWaitForSound(t *testing.T) {
	c := NewLEDController(slog.New(slog.NewTextHandler(io.Discard, nil)), nil, DefaultOptions())
	woke := make(chan bool, 1)
	go func() { woke <- c.WaitForSound(context.Background()) }()

	c.apply(tick, patterns.Output{}) // silence doesn't wake it
	select {
	case <-woke:
		t.Fatal("woke without music")
	case <-time.After(50 * time.Millisecond):
	}
	c.apply(tick, playing(0.5))
	select {
	case ok := <-woke:
		assert.True(t, ok)
	case <-time.After(time.Second):
		t.Fatal("music didn't wake it")
	}

	// Once idle again, a cancelled wait gives up.
	c.heardAt.Store(0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.False(t, c.WaitForSound(ctx))
}

// The controller follows the music whether or not the light is there (it
// drops off Wi-Fi now and then): colours go to the connection of the
// moment, and to none while there is none.
func TestColoursGoToTheCurrentConnection(t *testing.T) {
	c := NewLEDController(slog.New(slog.NewTextHandler(io.Discard, nil)), nil, DefaultOptions())
	analyzer := patterns.NewAnalyzer(patterns.DefaultOptions())
	frames := kickTrack(30 * time.Second)
	third := len(frames) / 3
	play := func(part []dsp.Features) {
		for _, f := range part {
			c.apply(f, analyzer.Process(f))
		}
	}
	sent := func(sink *fakeSink) func() bool {
		return func() bool { return len(sink.hues()) > 0 }
	}

	first := &fakeSink{}
	stop := startStream(t, c, first)
	play(frames[:third])
	require.Eventually(t, sent(first), time.Second, time.Millisecond, "colours reach the light")
	stop()
	before := len(first.hues())

	play(frames[third : 2*third]) // the light is away; the music goes on
	assert.InDelta(t, 128, c.lastMusic.Tempo, 2, "still following the music")

	second := &fakeSink{}
	startStream(t, c, second)
	play(frames[2*third:])
	require.Eventually(t, sent(second), time.Second, time.Millisecond, "the new connection gets the colours")
	assert.Len(t, first.hues(), before, "and the one that ended gets none")
}
