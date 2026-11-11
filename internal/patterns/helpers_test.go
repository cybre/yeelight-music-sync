package patterns

import (
	"math"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
)

const (
	frame      = 21333 * time.Microsecond // 1024 samples at 48 kHz
	beatPeriod = time.Minute / 128
)

// sound is one frame of music, in the terms the tests care about.
type sound struct {
	level float64 // level of the mid-range (body and presence)
	bass  float64 // level of the bass
	air   float64 // level of the treble

	kick, snare, hat float64 // onset strength in the bass, presence and treble

	centroid float64
	chroma   [12]float64
	pitch    float64
	salience float64
}

func (s sound) features() dsp.Features {
	f := dsp.Features{FrameDuration: frame, Centroid: s.centroid, Chroma: s.chroma, Pitch: s.pitch, PitchSalience: s.salience}
	f.Level = [dsp.NumRanges]float64{s.bass, s.level, s.level / 2, s.air}
	f.Flux[dsp.Low], f.Flux[dsp.Presence], f.Flux[dsp.Air] = s.kick, s.snare, s.hat
	return f
}

// song gives the sound at each moment.
type song func(t time.Duration) sound

// every reports whether t is in the first frame of a period.
func every(t, period time.Duration) bool { return t%period < frame }

// groove is a four-on-the-floor beat: a kick with a short bass note on
// every beat, hi-hats on the offbeats.
func groove(t time.Duration) sound {
	s := sound{level: 0.3, bass: 0.05, air: 0.05, centroid: 0.55}
	if phase := t % beatPeriod; phase < 4*frame {
		s.bass = 0.5
		if phase < frame {
			s.kick = 1.5
		}
	}
	if every(t+beatPeriod/2, beatPeriod) {
		s.hat = 1
	}
	return s
}

// breakdown is the same music without drums or bass, and quieter.
func breakdown(time.Duration) sound {
	return sound{level: 0.15, bass: 0.002, air: 0.02, centroid: 0.5}
}

func silence(time.Duration) sound { return sound{} }

// from shifts a song so that it starts at the given moment.
func from(start time.Duration, s song) song {
	return func(t time.Duration) sound { return s(t - start) }
}

// sections plays songs one after the other, switching at the given times.
func sections(at []time.Duration, parts ...song) song {
	return func(t time.Duration) sound {
		i := 0
		for i+1 < len(parts) && t >= at[i] {
			i++
		}
		return parts[i](t)
	}
}

type moment struct {
	at  time.Duration
	out Output
}

// play runs total of a song through a fresh Analyzer.
func play(total time.Duration, s song, opts ...Options) []moment {
	o := DefaultOptions()
	if len(opts) > 0 {
		o = opts[0]
	}
	a := NewAnalyzer(o)
	start := time.Unix(0, 0)
	var outs []moment
	for t := time.Duration(0); t < total; t += frame {
		f := s(t).features()
		f.Timestamp = start.Add(t)
		outs = append(outs, moment{t, a.Process(f)})
	}
	return outs
}

// options are the default options with change applied.
func options(change func(*Options)) Options {
	o := DefaultOptions()
	change(&o)
	return o
}

// when lists the moments at which pick holds.
func when(outs []moment, pick func(Output) bool) []time.Duration {
	var at []time.Duration
	for _, m := range outs {
		if pick(m.out) {
			at = append(at, m.at)
		}
	}
	return at
}

// last is the output at the end.
func last(outs []moment) Output { return outs[len(outs)-1].out }

// atTime is the output of the first frame at or after the given moment.
func atTime(outs []moment, t time.Duration) Output {
	return outs[min(int(math.Ceil(float64(t)/float64(frame))), len(outs)-1)].out
}
