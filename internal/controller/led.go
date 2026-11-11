package controller

import (
	"context"
	"log/slog"
	"math"
	"sync/atomic"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
	"github.com/cybre/yeelight-music-sync/internal/ui"
	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// LEDController turns analyzed audio into the light's colours. It follows
// the music for as long as Run runs, whether or not the light is there: what
// it has learned of the song (tempo, phrase, section, loudness) outlives the
// connection to the bulb, which can drop and come back (see Stream).
type LEDController struct {
	// writer sends to the bulb's current connection; nil while there is none.
	writer  atomic.Pointer[latestWriter]
	maxRate float64
	logger  *slog.Logger
	viz     *ui.Visualizer

	mapper    lightMapper
	last      LightState
	lastMusic patterns.Output

	// heardAt is when the music was last audible (Unix nanoseconds; zero
	// until something is, so the controller starts idle); heard is signalled
	// whenever it is. See Idle.
	heardAt   atomic.Int64
	heard     chan struct{}
	idleAfter time.Duration
}

// IdleAfter is how long nothing must have played before the controller is
// idle: the light can be turned off and left alone until music plays again.
// It is well beyond the gap between two songs.
const IdleAfter = 15 * time.Second

// Options tunes how the light reacts.
type Options struct {
	// Softness is how gently the brightness moves, from 0 (flashes jump in
	// and blink out) to 1 (they swell and fade slowly); see feelFor.
	Softness float64
	// Glide is how gently the colour moves, from 0 (colours cut from one to
	// the next) to 1 (they drift slowly); see feelFor. A drop's colour
	// always shows at once.
	Glide float64
	// Punch scales how deep the flashes on kicks and snares go: 0 is none
	// (the light only follows loudness), 1 the default.
	Punch float64
	// Colour scales how far harmony, melody and snares move the hue from
	// the section's home colour: 0 holds each section on one colour, 1 is
	// the default.
	Colour float64
	// BeatColour scales the step of hue each kick on the beat makes (to a
	// neighbouring shade and back on the next): 0 is none, 1 the default.
	// With it on, snares no longer nudge the hue.
	BeatColour float64
	// MaxRate caps colour updates per second, except those that carry a
	// beat (see latestWriter); <= 0 means no cap.
	MaxRate float64
}

// DefaultOptions returns the options the controller runs with unless told otherwise.
func DefaultOptions() Options {
	return Options{Softness: DefaultSoftness, Glide: DefaultGlide, Punch: DefaultPunch, Colour: DefaultColour, BeatColour: DefaultBeatColour, MaxRate: DefaultMaxRate}
}

// NewLEDController constructs a controller. Its colours go to the bulb while
// Stream runs.
func NewLEDController(logger *slog.Logger, viz *ui.Visualizer, opts Options) *LEDController {
	return &LEDController{
		maxRate:   opts.MaxRate,
		mapper:    newLightMapper(opts),
		logger:    logger,
		viz:       viz,
		heard:     make(chan struct{}, 1),
		idleAfter: IdleAfter,
	}
}

// Idle reports whether nothing has played for IdleAfter (or since the
// controller started). Safe to call from any goroutine.
func (c *LEDController) Idle() bool {
	return c.untilIdle() <= 0
}

// untilIdle is how long is left before the controller is idle, if nothing
// plays in the meantime.
func (c *LEDController) untilIdle() time.Duration {
	return c.idleAfter - time.Since(time.Unix(0, c.heardAt.Load()))
}

// WaitForIdle blocks while something is playing, until the controller is
// idle. It reports false if ctx ended first. Safe to call from any goroutine.
func (c *LEDController) WaitForIdle(ctx context.Context) bool {
	for left := c.untilIdle(); left > 0; left = c.untilIdle() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(left):
		}
	}
	return true
}

// WaitForSound blocks while the controller is idle, until something plays.
// It reports false if ctx ended first. Safe to call from any goroutine.
func (c *LEDController) WaitForSound(ctx context.Context) bool {
	for c.Idle() {
		select {
		case <-ctx.Done():
			return false
		case <-c.heard:
		}
	}
	return true
}

// Stream sends the controller's colours to sink (the bulb's music-mode
// connection) until ctx ends or the bulb fails (see latestWriter.run). The
// writes happen here, not in Run, so a slow one never holds up audio
// processing. Only one Stream may run at a time.
func (c *LEDController) Stream(ctx context.Context, sink ColorSink) error {
	w := newLatestWriter(sink, c.logger, c.maxRate)
	c.writer.Store(w)
	defer c.writer.Store(nil)
	return w.run(ctx)
}

// SetBackoff slows colour updates to a trickle while on, for when the bulb
// has stalled; see latestWriter.setBackoff. It applies to the current
// Stream only. Safe to call from any goroutine.
func (c *LEDController) SetBackoff(on bool) {
	if w := c.writer.Load(); w != nil {
		w.setBackoff(on)
	}
}

// Run reacts to analyzer output until ctx ends or in is closed, updating
// the visualizer and handing each colour to the current Stream, if any.
func (c *LEDController) Run(ctx context.Context, in <-chan dsp.Features, analyzer *patterns.Analyzer) error {
	debugTicker := time.NewTicker(2 * time.Second)
	defer debugTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case features, ok := <-in:
			if !ok {
				return nil
			}
			c.apply(features, analyzer.Process(features))
		case <-debugTicker.C:
			c.logger.Debug("audio reactive state",
				slog.Float64("hue", c.last.Hue),
				slog.Float64("sat", c.last.Saturation),
				slog.Float64("brightness", c.last.Brightness),
				slog.Float64("home", c.last.Home),
				slog.Float64("loudness", c.lastMusic.Loudness),
				slog.Float64("energy", c.lastMusic.Energy),
				slog.Float64("harmony", c.lastMusic.Harmony),
				slog.Float64("melody", c.lastMusic.Melody),
				slog.Float64("build", c.lastMusic.Build),
				slog.Float64("bpm", c.lastMusic.Tempo))
		}
	}
}

func (c *LEDController) apply(features dsp.Features, music patterns.Output) {
	c.last = c.mapper.step(features, music)
	c.lastMusic = music
	if music.Audible {
		c.heardAt.Store(time.Now().UnixNano())
		select {
		case c.heard <- struct{}{}:
		default:
		}
	}

	switch {
	case music.Drop > 0:
		c.logger.Debug("drop", slog.Float64("strength", music.Drop), slog.Float64("home", c.last.Home))
	case music.Section:
		c.logger.Debug("section", slog.Float64("energy", music.Energy), slog.Float64("home", c.last.Home))
	case c.last.Change:
		c.logger.Debug("phrase", slog.Float64("bpm", music.Tempo), slog.Float64("home", c.last.Home))
	}

	if c.viz != nil {
		c.viz.Update(ui.VisualizerFrame{
			Hue:          c.last.Hue,
			Saturation:   c.last.Saturation,
			Brightness:   c.last.Brightness,
			Loudness:     music.Loudness,
			Energy:       music.Energy,
			Beat:         music.Beat,
			BeatStrength: music.BeatStrength,
			Flash:        c.last.Flash,
			Bass:         music.Bass,
			Snare:        c.last.Pop,
			Sparkle:      c.last.Sparkle,
			Harmony:      music.Harmony,
			Melody:       music.Melody,
			Build:        music.Build,
			Tempo:        music.Tempo,
			BeatInPhrase: music.BeatInPhrase,
		})
	}

	// Without a connection the colour is dropped: the next one to connect
	// starts from the colour of that moment.
	if w := c.writer.Load(); w != nil {
		w.offer(commandFor(c.last, features.Timestamp))
	}
}

// commandFor turns a frame of mapped output into the colour sent to the bulb.
func commandFor(s LightState, captured time.Time) colorCommand {
	return colorCommand{
		hue:        uint16(int(math.Round(s.Hue)) % 360),
		saturation: uint8(utils.Clamp(int(math.Round(s.Saturation)), 0, 100)),
		brightness: uint8(utils.Clamp(int(math.Round(s.Brightness)), 1, 100)),
		captured:   captured,
		urgent:     s.Accent,
	}
}
