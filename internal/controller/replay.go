package controller

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
)

// Colour is a colour as sent to the bulb.
type Colour struct {
	Hue        int // 0..359
	Saturation int // 0..100
	Brightness int // 1..100
}

func (c colorCommand) colour() Colour {
	return Colour{Hue: int(c.hue), Saturation: int(c.saturation), Brightness: int(c.brightness)}
}

// ReplayFrame is what one frame of a replayed recording led to.
type ReplayFrame struct {
	Music patterns.Output
	Light LightState // what the mapping chose this frame
	Sent  bool       // whether the writer would have sent it
	Shown Colour     // what the light shows: the last colour sent
}

// Replay runs recorded features through a fresh analyzer and light mapping,
// as the controller does live, and decides which colours the writer would
// send under opts.MaxRate. It is deterministic: the same frames and options
// always give the same result, one ReplayFrame per frame. The strip's own stalls (and the back-off
// they trigger) are not simulated.
func Replay(frames []dsp.Features, analyzerOpts patterns.Options, opts Options) []ReplayFrame {
	analyzer := patterns.NewAnalyzer(analyzerOpts)
	mapper := newLightMapper(opts)
	writer := newLatestWriter(nil, slog.New(slog.NewTextHandler(io.Discard, nil)), opts.MaxRate)

	out := make([]ReplayFrame, len(frames))
	var (
		last   colorCommand
		lastAt time.Time
	)
	for i, f := range frames {
		music := analyzer.Process(f)
		light := mapper.step(f, music)
		cmd := commandFor(light, f.Timestamp)
		cmd, sent, _ := writer.admit(cmd, last, lastAt, f.Timestamp)
		if sent {
			last, lastAt = cmd, f.Timestamp
		}
		out[i] = ReplayFrame{Music: music, Light: light, Sent: sent, Shown: last.colour()}
	}
	return out
}

// Sender streams colours to a bulb through the live controller's writer:
// keep-alives during quiet passages and back-off while the bulb stalls, but
// no rate cap, since the caller decides which colours to send (a replay's
// already capped colours, say).
type Sender struct {
	w *latestWriter
}

// NewSender returns a sender for sink; call Run to start it.
func NewSender(sink ColorSink, logger *slog.Logger) *Sender {
	return &Sender{w: newLatestWriter(sink, logger, 0)}
}

// Run sends colours until ctx ends or the bulb fails (see latestWriter.run).
func (s *Sender) Run(ctx context.Context) error { return s.w.run(ctx) }

// Send hands over a colour. It never blocks: a newer colour replaces one
// still waiting.
func (s *Sender) Send(c Colour) {
	s.w.offer(colorCommand{hue: uint16(c.Hue), saturation: uint8(c.Saturation), brightness: uint8(c.Brightness)})
}

// SetBackoff slows sending while the bulb stalls (see strip.MonitorHealth).
func (s *Sender) SetBackoff(on bool) { s.w.setBackoff(on) }
