package controller

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/yeelight"
)

// fakeSink records colours; while gate is non-nil, each write waits for it.
type fakeSink struct {
	mu      sync.Mutex
	written []uint16 // hues, enough to identify each colour
	gate    chan struct{}
	started chan struct{} // receives once per write, before waiting on gate
	err     error
	// failUntil makes writes fail with a timeout until this time.
	failUntil time.Time

	keepAlives int
	// backlog is what Backlog reports; known is whether it reports anything.
	backlog yeelight.Backlog
	known   bool
}

func (s *fakeSink) Backlog() (yeelight.Backlog, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backlog, s.known
}

func (s *fakeSink) setBacklog(b yeelight.Backlog) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backlog, s.known = b, true
}

func (s *fakeSink) SetHSV(ctx context.Context, hue uint16, _, _ uint8) error {
	if s.started != nil {
		s.started <- struct{}{}
	}
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.failUntil) {
		return timeoutError{}
	}
	s.written = append(s.written, hue)
	return s.err
}

// timeoutError looks like a write deadline being exceeded.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func (s *fakeSink) KeepAlive(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepAlives++
	return nil
}

func (s *fakeSink) keepAliveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keepAlives
}

func (s *fakeSink) hues() []uint16 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]uint16(nil), s.written...)
}

// colour is a test colour identified by its hue. Colours with different hues
// also differ in saturation, so that none counts as too close to another to
// be worth sending (see colorCommand.settle).
func colour(hue uint16) colorCommand {
	return colorCommand{hue: hue, saturation: 50 + 10*uint8(hue%5), brightness: 50}
}

func startWriter(t *testing.T, sink ColorSink) (*latestWriter, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := newLatestWriter(sink, slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	done := make(chan error, 1)
	go func() { done <- w.run(ctx) }()
	return w, done
}

func TestWriterSendsNewestColourAfterSlowWrite(t *testing.T) {
	sink := &fakeSink{gate: make(chan struct{}), started: make(chan struct{}, 10)}
	w, _ := startWriter(t, sink)

	w.offer(colour(1))
	<-sink.started // the write of 1 is now in progress and blocked

	// Several frames arrive while the network is slow.
	for hue := uint16(2); hue <= 6; hue++ {
		w.offer(colour(hue))
	}

	sink.gate <- struct{}{} // finish writing 1
	<-sink.started          // next write starts
	sink.gate <- struct{}{}

	require.Eventually(t, func() bool { return len(sink.hues()) == 2 }, time.Second, time.Millisecond)
	assert.Equal(t, []uint16{1, 6}, sink.hues(), "stale colours must be skipped, not queued")
	assert.EqualValues(t, 4, w.replaced.Load())
}

func TestWriterSkipsRepeatedColour(t *testing.T) {
	sink := &fakeSink{started: make(chan struct{}, 10)}
	w, _ := startWriter(t, sink)

	w.offer(colour(5))
	<-sink.started
	require.Eventually(t, func() bool { return len(sink.hues()) == 1 }, time.Second, time.Millisecond)

	w.offer(colour(5))
	w.offer(colour(7))
	<-sink.started
	require.Eventually(t, func() bool { return len(sink.hues()) == 2 }, time.Second, time.Millisecond)
	assert.Equal(t, []uint16{5, 7}, sink.hues())
}

func TestWriterStopsOnWriteError(t *testing.T) {
	sink := &fakeSink{err: errors.New("connection reset")}
	w, done := startWriter(t, sink)

	w.offer(colour(1))
	select {
	case err := <-done:
		assert.ErrorContains(t, err, "connection reset")
	case <-time.After(time.Second):
		t.Fatal("writer did not stop on a write error")
	}
}

func TestOfferNeverBlocks(t *testing.T) {
	sink := &fakeSink{gate: make(chan struct{})} // every write blocks
	w, _ := startWriter(t, sink)

	finished := make(chan struct{})
	go func() {
		for hue := range uint16(1000) {
			w.offer(colour(hue))
		}
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("offer blocked while the sink was stuck")
	}
}

func TestWriterSendsKeepAlivesWhenIdle(t *testing.T) {
	sink := &fakeSink{started: make(chan struct{}, 100)}
	w, _ := startWriter(t, sink)

	time.Sleep(3 * keepAwakeInterval)
	assert.Zero(t, sink.keepAliveCount(), "nothing to keep alive before the first colour")

	w.offer(colour(5))
	<-sink.started

	// No more colours arrive (quiet passage, or audio capture stalled).
	time.Sleep(350 * time.Millisecond)

	n := sink.keepAliveCount()
	assert.GreaterOrEqual(t, n, 2, "should send a keep-alive about every %s", keepAwakeInterval)
	assert.LessOrEqual(t, n, 7)
	assert.Len(t, sink.hues(), 1, "keep-alives are not colour writes")
}

func TestWriterBackoffSlowsUpdates(t *testing.T) {
	sink := &fakeSink{started: make(chan struct{}, 1000)}
	w, _ := startWriter(t, sink)

	stream := func(d time.Duration, from uint16) uint16 {
		hue := from
		for end := time.Now().Add(d); time.Now().Before(end); hue++ {
			w.offer(colour(hue)) // a new colour every frame
			time.Sleep(10 * time.Millisecond)
		}
		return hue
	}

	w.setBackoff(true)
	hue := stream(600*time.Millisecond, 0)
	slow := len(sink.hues())
	assert.LessOrEqual(t, slow, 5, "at most one write per %s while backed off", backoffInterval)
	assert.GreaterOrEqual(t, slow, 2, "but the light still updates")

	w.setBackoff(false)
	stream(300*time.Millisecond, hue)
	assert.Greater(t, len(sink.hues())-slow, 10, "full rate again once the bulb answers")
}

func TestWriterRidesOutAStall(t *testing.T) {
	sink := &fakeSink{failUntil: time.Now().Add(300 * time.Millisecond)}
	w, done := startWriter(t, sink)

	hue := uint16(0)
	stream := func(d time.Duration) {
		for end := time.Now().Add(d); time.Now().Before(end); hue++ {
			w.offer(colour(hue)) // a new colour every frame
			time.Sleep(10 * time.Millisecond)
		}
	}

	stream(150 * time.Millisecond)
	assert.True(t, w.stalled.Load(), "a stall switches on the back-off")
	assert.Equal(t, backoffInterval, w.minGap(true))

	stream(750 * time.Millisecond) // the light takes colours again from 300 ms, at the next try
	select {
	case err := <-done:
		t.Fatalf("writer stopped during a short stall: %v", err)
	default:
	}
	assert.False(t, w.stalled.Load(), "the back-off ends once the light takes a colour")
	assert.Greater(t, len(sink.hues()), 10, "full rate again after the stall")
}

func TestWriterStallAndHealthBackoffsAreIndependent(t *testing.T) {
	w := newLatestWriter(&fakeSink{}, slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	assert.Zero(t, w.minGap(true))

	w.stalled.Store(true) // as run does when writes stall
	w.setBackoff(false)   // the health check, which saw nothing wrong
	assert.Equal(t, backoffInterval, w.minGap(true), "the health check doesn't end the writer's own back-off")

	w.stalled.Store(false)
	w.setBackoff(true)
	assert.Equal(t, backoffInterval, w.minGap(true), "nor does a write getting through end the health check's")

	w.setBackoff(false)
	assert.Zero(t, w.minGap(true))
}

func TestWriterGivesUpAfterALongStall(t *testing.T) {
	sink := &fakeSink{failUntil: time.Now().Add(time.Hour)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := newLatestWriter(sink, slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	w.maxStall = 150 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- w.run(ctx) }()

	go func() {
		for hue := uint16(0); ctx.Err() == nil; hue++ {
			w.offer(colour(hue))
			time.Sleep(10 * time.Millisecond)
		}
	}()

	select {
	case err := <-done:
		assert.ErrorContains(t, err, "not taking colours")
	case <-time.After(2 * time.Second):
		t.Fatal("writer kept going through an endless stall")
	}
}

func startCappedWriter(t *testing.T, sink ColorSink, maxRate float64) *latestWriter {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := newLatestWriter(sink, slog.New(slog.NewTextHandler(io.Discard, nil)), maxRate)
	go func() { _ = w.run(ctx) }()
	return w
}

func TestWriterCapsTheRate(t *testing.T) {
	sink := &fakeSink{}
	w := startCappedWriter(t, sink, 20)

	for hue := range uint16(60) { // ~600 ms of frames, a new colour every 10 ms
		w.offer(colour(hue))
		time.Sleep(10 * time.Millisecond)
	}
	n := len(sink.hues())
	assert.LessOrEqual(t, n, 14, "about one write per 50 ms")
	assert.GreaterOrEqual(t, n, 8, "the light still follows the colours")
	assert.Positive(t, w.throttled.Load())
}

func TestUrgentColoursSkipTheCap(t *testing.T) {
	sink := &fakeSink{started: make(chan struct{}, 10)}
	w := startCappedWriter(t, sink, 2) // one ordinary write per 500 ms

	w.offer(colour(1))
	<-sink.started
	beat := colour(2)
	beat.urgent = true
	w.offer(beat)
	select {
	case <-sink.started:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("a beat waited for the rate cap")
	}

	w.offer(colour(3)) // ordinary again: waits its turn
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, []uint16{1, 2}, sink.hues())
}

func TestBackoffAppliesToUrgentColoursToo(t *testing.T) {
	sink := &fakeSink{started: make(chan struct{}, 10)}
	w := startCappedWriter(t, sink, 0)
	w.setBackoff(true)

	w.offer(colour(1))
	<-sink.started
	beat := colour(2)
	beat.urgent = true
	w.offer(beat)
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, []uint16{1}, sink.hues(), "a stalled strip gets nothing extra")
}

func TestWriterHoldsColoursWhileTheLightIsBehind(t *testing.T) {
	sink := &fakeSink{}
	w, _ := startWriter(t, sink)

	w.offer(colour(1))
	require.Eventually(t, func() bool { return len(sink.hues()) == 1 }, time.Second, time.Millisecond)

	// The light's Wi-Fi stalls: what was sent sits unacknowledged.
	sink.setBacklog(yeelight.Backlog{InFlight: 2 * maxInFlight})
	for hue := uint16(2); hue <= 6; hue++ {
		w.offer(colour(hue))
		time.Sleep(10 * time.Millisecond)
	}
	assert.Equal(t, []uint16{1}, sink.hues(), "nothing is written into a clogged connection")
	assert.Zero(t, sink.keepAliveCount(), "nor keep-alives")

	// It catches up: only the newest colour goes out.
	sink.setBacklog(yeelight.Backlog{})
	require.Eventually(t, func() bool { return len(sink.hues()) == 2 }, time.Second, time.Millisecond)
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, []uint16{1, 6}, sink.hues(), "the stale colours in between are never sent")
}

func TestWriterHoldsColoursWhileTheLightHasCommandsUnread(t *testing.T) {
	sink := &fakeSink{}
	w, _ := startWriter(t, sink)
	sink.setBacklog(yeelight.Backlog{Unread: 400})
	w.offer(colour(1))
	time.Sleep(30 * time.Millisecond)
	assert.Empty(t, sink.hues())
	sink.setBacklog(yeelight.Backlog{})
	require.Eventually(t, func() bool { return len(sink.hues()) == 1 }, time.Second, time.Millisecond)
}

func TestWriterDropsAHeldColourTheLightAlreadyShows(t *testing.T) {
	sink := &fakeSink{}
	w, _ := startWriter(t, sink)
	w.offer(colour(1))
	require.Eventually(t, func() bool { return len(sink.hues()) == 1 }, time.Second, time.Millisecond)

	sink.setBacklog(yeelight.Backlog{InFlight: 2 * maxInFlight})
	w.offer(colour(2))
	time.Sleep(10 * time.Millisecond)
	w.offer(colour(1)) // back to what the light shows: nothing left to send
	time.Sleep(10 * time.Millisecond)
	sink.setBacklog(yeelight.Backlog{})
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, []uint16{1}, sink.hues())
}

func TestWriterGivesUpWhenTheLightNeverCatchesUp(t *testing.T) {
	sink := &fakeSink{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := newLatestWriter(sink, slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	w.maxStall = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- w.run(ctx) }()

	sink.setBacklog(yeelight.Backlog{InFlight: 2 * maxInFlight})
	w.offer(colour(1))
	select {
	case err := <-done:
		assert.ErrorContains(t, err, "not taking colours")
	case <-time.After(stallAfter + 2*time.Second):
		t.Fatal("the writer kept waiting for a light that is gone")
	}
}

func TestBarelyDifferentColoursAreNotSent(t *testing.T) {
	last := colorCommand{hue: 359, saturation: 90, brightness: 50}

	near := colorCommand{hue: 1, saturation: 91, brightness: 51}
	assert.True(t, near.settle(last).sameColour(last), "two degrees round the wheel, one step of saturation and brightness")

	hue := colorCommand{hue: 3, saturation: 90, brightness: 51}.settle(last)
	assert.Equal(t, uint16(3), hue.hue, "a visible turn of hue is sent")
	assert.Equal(t, last.brightness, hue.brightness, "without the brightness that barely moved")

	flash := colorCommand{hue: 359, saturation: 90, brightness: 51, urgent: true}.settle(last)
	assert.Equal(t, uint8(51), flash.brightness, "a flash is sent exactly")

	bright := colorCommand{hue: 0, saturation: 91, brightness: 53}.settle(last)
	assert.Equal(t, colorCommand{hue: 359, saturation: 90, brightness: 53}, bright, "brightness alone")
}
