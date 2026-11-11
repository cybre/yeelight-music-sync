package dsp

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sampleRate = 48000
	frameSize  = 1024
)

func TestLogFrequencyNorm(t *testing.T) {
	assert.Equal(t, 0.0, LogFrequencyNorm(0))
	assert.Equal(t, 0.0, LogFrequencyNorm(100))
	assert.InDelta(t, 0.5, LogFrequencyNorm(1000), 1e-9)
	assert.InDelta(t, 1.0, LogFrequencyNorm(10000), 1e-9)
	assert.Equal(t, 1.0, LogFrequencyNorm(20000))
}

// tone is a sine at hz with the given amplitude, sounding from start to end
// (in seconds) and fading in over attack; harmonics above 1 add overtones,
// each half the one below.
type tone struct {
	hz, amplitude float64
	start, end    float64
	attack        float64
	harmonics     int
}

// render mixes tones into seconds of audio.
func render(seconds float64, tones ...tone) []float64 {
	out := make([]float64, int(seconds*sampleRate))
	for _, tn := range tones {
		for i := range out {
			at := float64(i) / sampleRate
			if at < tn.start || at >= tn.end {
				continue
			}
			amp := tn.amplitude
			if tn.attack > 0 {
				amp *= min((at-tn.start)/tn.attack, 1)
			}
			for h := 1; h <= max(tn.harmonics, 1); h++ {
				out[i] += amp * math.Sin(2*math.Pi*tn.hz*float64(h)*at)
				amp /= 2
			}
		}
	}
	return out
}

// analyze runs audio through a fresh Analyzer, frame by frame.
func analyze(audio []float64) []Features {
	a := NewAnalyzer(sampleRate, frameSize)
	var out []Features
	for i := 0; i+frameSize <= len(audio); i += frameSize {
		out = append(out, a.Process(audio[i:i+frameSize], time.Unix(0, 0)))
	}
	return out
}

// frameAt is the index of the frame that holds the given moment.
func frameAt(seconds float64) int {
	return int(seconds * sampleRate / frameSize)
}

func TestSteadyToneLevelCentroidAndPitch(t *testing.T) {
	frames := analyze(render(1, tone{hz: 440, amplitude: 0.5, end: 1}))
	f := frames[len(frames)-1]

	assert.Greater(t, f.Level[Body], 0.4, "440 Hz is in the body range")
	for _, r := range []Range{Low, Presence, Air} {
		assert.Less(t, f.Level[r], 0.01, "range %d should be empty", r)
	}
	assert.InDelta(t, LogFrequencyNorm(440), f.Centroid, 0.03)
	assert.Greater(t, f.Chroma[9], 0.9, "440 Hz is an A")
	assert.InDelta(t, 69, f.Pitch, 0.5)
	assert.Greater(t, f.PitchSalience, 0.5)

	for r, flux := range f.Flux {
		assert.Less(t, flux, 0.02, "a steady tone has no onsets (range %d)", r)
	}
}

func TestOnsetsShowInTheirRange(t *testing.T) {
	for name, tc := range map[string]struct {
		hz  float64
		rng Range
	}{
		"kick":   {60, Low},
		"snare":  {2000, Presence},
		"hi-hat": {9000, Air},
	} {
		t.Run(name, func(t *testing.T) {
			// The music playing sets the level onsets are measured against.
			frames := analyze(render(2,
				tone{hz: 500, amplitude: 0.3, end: 2},
				tone{hz: tc.hz, amplitude: 0.5, start: 1.5, end: 1.6, attack: 0.003}))
			at := frameAt(1.5)
			// The attack can straddle two frames.
			hit := frames[at].Flux[tc.rng] + frames[at+1].Flux[tc.rng]
			assert.Greater(t, hit, 0.5)
			for r := Low; r < NumRanges; r++ {
				if r != tc.rng {
					assert.Less(t, frames[at].Flux[r]+frames[at+1].Flux[r], hit/3, "range %d", r)
				}
			}
			assert.Less(t, frames[at-2].Flux[tc.rng], 0.01, "nothing before the hit")
			assert.Less(t, frames[at+3].Flux[tc.rng], 0.05, "nothing once it sounds")
		})
	}
}

func TestOnsetStrengthDoesNotDependOnGain(t *testing.T) {
	hit := func(gain float64) float64 {
		// Steady music sets the reference; then a kick.
		frames := analyze(render(3,
			tone{hz: 1000, amplitude: 0.3 * gain, end: 3},
			tone{hz: 60, amplitude: 0.5 * gain, start: 2, end: 2.1, attack: 0.003}))
		at := frameAt(2)
		return frames[at].Flux[Low] + frames[at+1].Flux[Low]
	}
	loud, quiet := hit(1), hit(0.05)
	require.Greater(t, loud, 0.5)
	assert.InDelta(t, loud, quiet, 0.05*loud)
}

func TestChromaOfAChord(t *testing.T) {
	// C major: C4, E4, G4.
	frames := analyze(render(1,
		tone{hz: 261.63, amplitude: 0.3, end: 1},
		tone{hz: 329.63, amplitude: 0.3, end: 1},
		tone{hz: 392.00, amplitude: 0.3, end: 1}))
	chroma := frames[len(frames)-1].Chroma

	sum := 0.0
	for _, c := range chroma {
		sum += c
	}
	assert.InDelta(t, 1, sum, 1e-9)
	for _, class := range []int{0, 4, 7} {
		assert.Greater(t, chroma[class], 0.25, "pitch class %d is in the chord", class)
	}
	assert.Less(t, chroma[1]+chroma[2]+chroma[6]+chroma[10], 0.05, "notes outside the chord are silent")
}

func TestSilenceHasNoPitch(t *testing.T) {
	f := analyze(make([]float64, sampleRate))[10]
	assert.Zero(t, f.Pitch)
	assert.Zero(t, f.PitchSalience)
	assert.Equal(t, [12]float64{}, f.Chroma)
}

func TestMelodyPitchFollowsTheVoice(t *testing.T) {
	// A voice (a tone with overtones) over a quieter, lower accompaniment
	// sings A3, then E4.
	frames := analyze(render(2,
		tone{hz: 110, amplitude: 0.15, end: 2},
		tone{hz: 220, amplitude: 0.4, end: 1, harmonics: 4},
		tone{hz: 329.63, amplitude: 0.4, start: 1, end: 2, harmonics: 4}))

	assert.InDelta(t, 57, frames[frameAt(0.8)].Pitch, 0.5, "A3")
	assert.InDelta(t, 64, frames[frameAt(1.8)].Pitch, 0.5, "E4")
	assert.Greater(t, frames[frameAt(1.8)].PitchSalience, 0.3)
}

func TestAnalyzerHandlesOtherFrameSizes(t *testing.T) {
	for _, n := range []int{256, 512, 4096} {
		a := NewAnalyzer(44100, n)
		frame := make([]float64, n)
		for i := range frame {
			frame[i] = 0.5 * math.Sin(2*math.Pi*1000*float64(i)/44100)
		}
		var f Features
		for range 8 {
			f = a.Process(frame, time.Unix(0, 0))
		}
		assert.Greater(t, f.Level[Presence], 0.3, "frame size %d", n)
		assert.InDelta(t, float64(n)/44100, f.FrameDuration.Seconds(), 1e-6)
	}
}
