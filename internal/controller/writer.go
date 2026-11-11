package controller

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"sync/atomic"
	"time"

	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/utils"
	"github.com/cybre/yeelight-music-sync/internal/yeelight"
)

// ColorSink receives colours: the bulb's music-mode connection in production.
type ColorSink interface {
	SetHSV(ctx context.Context, hue uint16, saturation, brightness uint8) error
	// KeepAlive sends a harmless command that leaves the light unchanged.
	KeepAlive(ctx context.Context) error
	// Backlog reports how much of what was sent the light has yet to take
	// in; ok is false if that can't be known.
	Backlog() (backlog yeelight.Backlog, ok bool)
}

type colorCommand struct {
	hue        uint16
	saturation uint8
	brightness uint8
	captured   time.Time // when the audio that produced this colour was captured
	// urgent colours (a beat flash rising, a drop hit) skip the rate cap, so
	// beats land on time however low the cap is.
	urgent bool
}

func (c colorCommand) sameColour(o colorCommand) bool {
	return c.hue == o.hue && c.saturation == o.saturation && c.brightness == o.brightness
}

// Changes smaller than these can't be seen, but each would cost the light a
// command, and it can only take about 50 a second. A hue and saturation
// within hueStep and saturationStep of the last ones sent stay as they are;
// so does a brightness within brightnessStep, unless the colour is urgent (a
// flash must rise and peak exactly).
const (
	hueStep        = 3
	saturationStep = 3
	brightnessStep = 2
)

// settle returns cmd with the parts that barely differ from last (the colour
// the light shows) set back to last's, so they are not sent again.
func (c colorCommand) settle(last colorCommand) colorCommand {
	turn := (int(c.hue)-int(last.hue)+540)%360 - 180
	if abs(turn) < hueStep && abs(int(c.saturation)-int(last.saturation)) < saturationStep {
		c.hue, c.saturation = last.hue, last.saturation
	}
	if !c.urgent && abs(int(c.brightness)-int(last.brightness)) < brightnessStep {
		c.brightness = last.brightness
	}
	return c
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

const (
	latencyLogInterval = 2 * time.Second

	// keepAwakeInterval is the longest the writer stays quiet. When nothing
	// has been sent for this long it sends a keep-alive, because a bulb that
	// sees no traffic lets its Wi-Fi doze; packets then pile up at the
	// router, and the burst when the music returns stalls the connection for
	// seconds (observed on the Light Strip Pro after pauses and song
	// switches). The keep-alive runs on its own timer, so it continues even
	// if no colours arrive at all. (The music-mode connection also keeps the
	// bulb's radio awake with filler packets; this keep-alive stays as the
	// command-level check that the connection is still taking writes.)
	keepAwakeInterval = 100 * time.Millisecond

	// backoffInterval is the minimum gap between writes while backed off
	// (see minGap): at most 5 updates per second, urgent or not.
	backoffInterval = 200 * time.Millisecond

	// DefaultMaxRate is the default cap on colour updates per second (urgent
	// ones aside): none. Changes too small to see are not sent (see settle)
	// and colours wait while the light is behind (see maxInFlight), which
	// between them keep the stream within what the light can take; a cap on
	// top only makes fades coarser.
	DefaultMaxRate = 0.0

	// maxInFlight is how many bytes may be on their way to the light,
	// unacknowledged, before the next colour waits: about two updates. With
	// a healthy link an update is acknowledged within 50 ms or so and this
	// never bites; when the light's Wi-Fi slows or stops, colours are held
	// here (the newest replacing the one waiting) instead of piling up in
	// the socket, where the light would later work through all of them.
	maxInFlight = 200
	// congestedRetry is how often a held colour is tried again.
	congestedRetry = 4 * time.Millisecond
	// stallAfter is how long the light may take nothing before that counts
	// as a stall.
	stallAfter = time.Second

	// defaultMaxStall is how long writes may keep timing out before run gives up.
	// The strip occasionally stops reading for several seconds (most likely a
	// Wi-Fi dropout) and then recovers on its own; riding that out beats
	// failing the whole session.
	defaultMaxStall = 30 * time.Second
)

// latestWriter sends colours to the sink on its own goroutine, so the audio
// pipeline never waits on the network. offer never blocks: if a write is in
// progress, a newer colour replaces the one waiting, so a slow write delays
// at most one update instead of building a backlog the light then lags behind.
type latestWriter struct {
	sink   ColorSink
	logger *slog.Logger
	slot   chan colorCommand // holds at most the newest unsent colour

	replaced  atomic.Int64  // colours superseded before they were sent
	throttled atomic.Int64  // colours skipped by the rate cap or the back-off
	held      atomic.Int64  // times a colour had to wait for the light to catch up
	backoff   atomic.Bool   // asked for from outside (see setBackoff)
	stalled   atomic.Bool   // run found the light taking nothing; cleared by the next colour it takes
	interval  time.Duration // minimum gap between colour writes that aren't urgent; 0 = none
	maxStall  time.Duration
}

// newLatestWriter returns a writer that sends at most maxRate colours per
// second, not counting urgent ones; maxRate <= 0 means no cap.
func newLatestWriter(sink ColorSink, logger *slog.Logger, maxRate float64) *latestWriter {
	w := &latestWriter{sink: sink, logger: logger, slot: make(chan colorCommand, 1), maxStall: defaultMaxStall}
	if maxRate > 0 {
		w.interval = time.Duration(float64(time.Second) / maxRate)
	}
	return w
}

// offer hands over the newest colour, replacing one still waiting. It must be
// called from a single goroutine.
func (w *latestWriter) offer(cmd colorCommand) {
	if n := utils.SendNewest(w.slot, cmd); n > 0 {
		w.replaced.Add(int64(n))
	}
}

// setBackoff slows writes to at most one per backoffInterval while on. Used
// while the bulb is stalled: it keeps reading commands it can't apply, and
// flooding it builds a backlog it must work through before showing current
// colours again. It is independent of the back-off the writer applies on its
// own while writes stall: turning this one off doesn't end that one, nor the
// other way round. Safe to call from any goroutine.
func (w *latestWriter) setBackoff(on bool) {
	w.backoff.Store(on)
}

// minGap is the shortest allowed time since the last colour before writing
// this one.
func (w *latestWriter) minGap(urgent bool) time.Duration {
	switch {
	case w.backoff.Load() || w.stalled.Load():
		return backoffInterval
	case urgent:
		return 0
	}
	return w.interval
}

// admit decides whether cmd is written, given the last colour written at
// lastAt (zero before the first), and returns it as it should be written
// (see settle). A colour that barely differs from the last is skipped; so is
// one that comes sooner than minGap after it (throttled).
func (w *latestWriter) admit(cmd, last colorCommand, lastAt, now time.Time) (out colorCommand, send, throttled bool) {
	if lastAt.IsZero() {
		return cmd, true, false
	}
	cmd = cmd.settle(last)
	switch {
	case cmd.sameColour(last):
		return cmd, false, false
	case now.Sub(lastAt) < w.minGap(cmd.urgent):
		return cmd, false, true
	}
	return cmd, true, false
}

// clear reports whether the light has taken in enough of what was sent for
// another colour not to queue behind earlier ones. When that can't be known
// it says yes.
func (w *latestWriter) clear() bool {
	b, ok := w.sink.Backlog()
	return !ok || (b.InFlight < maxInFlight && b.Unread == 0)
}

// run sends colours until ctx ends, a write fails with something other than a
// timeout, or the light takes nothing for maxStall. Identical consecutive
// colours are skipped. A colour is only written once the light has taken in
// what was sent before it (see clear); until then it waits, and a newer
// colour takes its place, so the light never works through a queue of stale
// ones. A keep-alive goes out whenever nothing has been sent for
// keepAwakeInterval. Every latencyLogInterval it logs how long colours took
// from audio capture to being written.
func (w *latestWriter) run(ctx context.Context) error {
	logTicker := time.NewTicker(latencyLogInterval)
	defer logTicker.Stop()
	awakeTicker := time.NewTicker(keepAwakeInterval / 2)
	defer awakeTicker.Stop()
	retryTicker := time.NewTicker(congestedRetry)
	defer retryTicker.Stop()

	var (
		last       colorCommand
		lastColour time.Time // last colour write; zero until the first one
		lastWrite  time.Time // last write of any kind, colour or keep-alive
		latencies  []time.Duration

		held         *colorCommand // the newest colour, waiting for the light to catch up
		stalledSince time.Time     // since when the light has taken nothing
	)
	// stalled notes that the light is not taking colours (a write timed out,
	// or it has not caught up for stallAfter) and reports whether that has
	// gone on for too long.
	stalled := func() bool {
		if stalledSince.IsZero() {
			stalledSince = time.Now()
			w.logger.Warn("strip not taking colours; backing off")
			w.stalled.Store(true)
		}
		return time.Since(stalledSince) > w.maxStall
	}
	recovered := func() {
		if !stalledSince.IsZero() {
			w.logger.Info("strip taking colours again; full update rate", slog.Duration("after", time.Since(stalledSince).Round(time.Millisecond)))
			stalledSince = time.Time{}
			w.stalled.Store(false)
		}
	}
	// handle decides whether a write error ends the run. A timeout means the
	// strip has stopped reading: keep going until maxStall.
	handle := func(err error) error {
		if err == nil {
			return nil
		}
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			return err
		}
		if stalled() {
			return eris.Wrapf(err, "strip not taking colours for %s", w.maxStall)
		}
		return nil
	}
	var congestedSince time.Time
	// flush writes the held colour if the light is ready for it.
	flush := func() error {
		if held == nil {
			return nil
		}
		if !w.clear() {
			if congestedSince.IsZero() {
				congestedSince = time.Now()
				w.held.Add(1)
			}
			if time.Since(congestedSince) > stallAfter && stalled() {
				return eris.Errorf("strip not taking colours for %s", w.maxStall)
			}
			return nil
		}
		congestedSince = time.Time{}
		cmd := *held
		held = nil
		err := w.sink.SetHSV(ctx, cmd.hue, cmd.saturation, cmd.brightness)
		if err := handle(err); err != nil {
			return err
		}
		lastColour, lastWrite = time.Now(), time.Now()
		if err != nil {
			return nil // not delivered: don't treat it as the current colour
		}
		recovered()
		last = cmd
		if !cmd.captured.IsZero() {
			latencies = append(latencies, time.Since(cmd.captured))
		}
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case cmd := <-w.slot:
			cmd, send, throttled := w.admit(cmd, last, lastColour, time.Now())
			switch {
			case send:
				held = &cmd
			case throttled:
				w.throttled.Add(1) // a later frame carries the colour on
			default:
				held = nil // back to the colour the light already shows
			}
			if err := flush(); err != nil {
				return err
			}
		case <-retryTicker.C:
			if err := flush(); err != nil {
				return err
			}
		case <-awakeTicker.C:
			// While colours are waiting or in flight there is traffic already.
			if lastColour.IsZero() || held != nil || !stalledSince.IsZero() || time.Since(lastWrite) < max(keepAwakeInterval, w.minGap(false)) || !w.clear() {
				continue
			}
			if err := handle(w.sink.KeepAlive(ctx)); err != nil {
				return err
			}
			lastWrite = time.Now()
		case <-logTicker.C:
			w.logLatency(latencies)
			latencies = latencies[:0]
		}
	}
}

func (w *latestWriter) logLatency(latencies []time.Duration) {
	replaced, throttled, held := w.replaced.Swap(0), w.throttled.Swap(0), w.held.Swap(0)
	if len(latencies) == 0 {
		return
	}
	backlog, _ := w.sink.Backlog()
	slices.Sort(latencies)
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	w.logger.Debug("latency",
		slog.Int("sent", len(latencies)),
		slog.Int64("replaced", replaced),
		slog.Int64("throttled", throttled),
		slog.Int64("held", held),
		slog.Int("in_flight_bytes", backlog.InFlight),
		slog.Int("unread_bytes", backlog.Unread),
		slog.Float64("rtt_ms", ms(backlog.RTT)),
		slog.Float64("capture_to_send_p50_ms", ms(latencies[len(latencies)/2])),
		slog.Float64("capture_to_send_max_ms", ms(latencies[len(latencies)-1])))
}
