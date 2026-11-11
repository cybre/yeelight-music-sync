package patterns

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// chord is steady music sounding the given pitch classes equally.
func chord(classes ...int) song {
	var chroma [12]float64
	for _, c := range classes {
		chroma[c] = 1 / float64(len(classes))
	}
	return func(time.Duration) sound { return sound{level: 0.3, centroid: 0.55, chroma: chroma} }
}

var (
	cMajor = chord(0, 4, 7)
	gMajor = chord(7, 11, 2)
	fMajor = chord(5, 9, 0)
)

func TestHarmonyFollowsTheChords(t *testing.T) {
	// A long stretch of C major sets the tonal centre; then G, C, F, G.
	at := []time.Duration{30 * time.Second, 33 * time.Second, 36 * time.Second, 39 * time.Second}
	outs := play(42*time.Second, sections(at, cMajor, gMajor, cMajor, fMajor, gMajor))

	home := atTime(outs, at[0]-frame).Harmony
	g := atTime(outs, at[1]-frame).Harmony
	back := atTime(outs, at[2]-frame).Harmony
	f := atTime(outs, at[3]-frame).Harmony
	again := last(outs).Harmony

	assert.InDelta(t, 0, home, 0.02, "the chord the music sits on is home")
	assert.Greater(t, g, 0.25, "a fifth up is one way")
	assert.Less(t, f, -0.25, "a fifth down is the other")
	assert.InDelta(t, 0, back, 0.12, "back on the home chord")
	assert.InDelta(t, g, again, 0.1, "the same chord is the same place")
}

func TestHarmonyIsZeroWithoutClearNotes(t *testing.T) {
	noise := func(time.Duration) sound {
		s := sound{level: 0.3, centroid: 0.55}
		for i := range s.chroma {
			s.chroma[i] = 1.0 / 12
		}
		return s
	}
	for name, s := range map[string]song{"noise": noise, "drums only": steady(0.3)} {
		outs := play(20*time.Second, sections([]time.Duration{10 * time.Second}, cMajor, s))
		assert.InDelta(t, 0, last(outs).Harmony, 0.02, name)
	}
}

// voice is steady music with a clear voice at the given pitch.
func voice(pitch float64) song {
	return func(time.Duration) sound { return sound{level: 0.3, centroid: 0.55, pitch: pitch, salience: 0.6} }
}

func TestMelodyIsThePitchAgainstItsAverage(t *testing.T) {
	at := []time.Duration{10 * time.Second, 11 * time.Second, 12 * time.Second}
	outs := play(16*time.Second, sections(at, voice(60), voice(67), voice(55), steady(0.3)))

	assert.InDelta(t, 0, atTime(outs, at[0]-frame).Melody, 0.02)
	assert.Greater(t, atTime(outs, at[1]-frame).Melody, 0.7, "a fifth up")
	assert.Less(t, atTime(outs, at[2]-frame).Melody, -0.5, "a fourth below where it started")
	assert.InDelta(t, 0, last(outs).Melody, 0.05, "without a voice it returns to rest")
}

func TestMelodyIgnoresAStrayPitch(t *testing.T) {
	slip := 10 * time.Second
	outs := play(11*time.Second, func(t time.Duration) sound {
		if t >= slip && t < slip+2*frame {
			return voice(72)(t) // an octave slip, two frames long
		}
		return voice(60)(t)
	})
	for _, m := range outs {
		assert.InDelta(t, 0, m.out.Melody, 0.03, "at %v", m.at)
	}
}

func TestQuietPitchIsNotAVoice(t *testing.T) {
	faint := func(pitch float64) song {
		return func(time.Duration) sound { return sound{level: 0.3, centroid: 0.55, pitch: pitch, salience: 0.1} }
	}
	outs := play(12*time.Second, sections([]time.Duration{10 * time.Second}, faint(60), faint(67)))
	assert.InDelta(t, 0, last(outs).Melody, 0.01)
}
