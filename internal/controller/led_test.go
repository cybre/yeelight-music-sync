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
