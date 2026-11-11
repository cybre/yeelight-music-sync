package patterns

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// steady is plain music at the given level: no drums, no bass.
func steady(level float64) song {
	return func(time.Duration) sound { return sound{level: level, air: level / 10, centroid: 0.55} }
}

func TestKicksAreBeats(t *testing.T) {
	outs := play(8*time.Second, groove)
	beats := when(outs, func(o Output) bool { return o.Beat })

	assert.InDelta(t, 17, len(beats), 1, "one beat per kick")
	for _, at := range beats {
		assert.Less(t, at%beatPeriod, frame, "beat at %v is not on a kick", at)
	}
	for _, m := range outs {
		if m.out.Beat {
			assert.Equal(t, m.out.Kick, m.out.BeatStrength)
			assert.Greater(t, m.out.Kick, 0.9)
		}
	}
	hats := when(outs, func(o Output) bool { return o.Hat > 0 })
	assert.InDelta(t, 17, len(hats), 1)
	assert.Empty(t, when(outs, func(o Output) bool { return o.Snare > 0 }))
}

func TestLoudnessIsRelativeToTheLoudestRecentMusic(t *testing.T) {
	quiet, off := 5*time.Second, 8*time.Second
	outs := play(11*time.Second, sections([]time.Duration{quiet, off}, steady(0.3), steady(0.03), silence))

	loud := atTime(outs, quiet-frame)
	assert.InDelta(t, 1, loud.Loudness, 0.02)
	assert.True(t, loud.Audible)

	// 20 dB down is two thirds of the way down the 30 dB scale.
	assert.InDelta(t, 1.0/3, atTime(outs, off-frame).Loudness, 0.03)

	end := last(outs)
	assert.False(t, end.Audible)
	assert.Zero(t, end.Loudness)
	assert.Less(t, end.Energy, 0.1)
}

func TestOneLoudClickDoesNotQuietenTheMusicAfterIt(t *testing.T) {
	click := 5 * time.Second
	outs := play(7*time.Second, func(t time.Duration) sound {
		if t >= click && t < click+frame {
			return sound{level: 6} // 26 dB above the music, one frame long
		}
		return steady(0.3)(t)
	})
	assert.Greater(t, atTime(outs, click+time.Second).Loudness, 0.85)
}

func TestLevelFollowsTheEnvelope(t *testing.T) {
	strike := 5 * time.Second
	outs := play(7*time.Second, func(t time.Duration) sound {
		if t >= strike && t < strike+2*frame {
			return sound{level: 0.6}
		}
		return steady(0.3)(t)
	})
	before := atTime(outs, strike-frame).Level
	assert.Greater(t, atTime(outs, strike).Level, before+0.15, "the level rises with the strike, at once")
	assert.Greater(t, atTime(outs, strike+150*time.Millisecond).Level, before+0.03, "and falls as the sound fades")
	assert.InDelta(t, before, atTime(outs, strike+time.Second).Level, 0.02)
	assert.InDelta(t, atTime(outs, strike-frame).Loudness, atTime(outs, strike+2*frame).Loudness, 0.1, "the loudness barely moves")
}

func TestBassStaysUpWhileANoteIsHeld(t *testing.T) {
	on, off := 3*time.Second, 5*time.Second
	outs := play(7*time.Second, func(t time.Duration) sound {
		s := steady(0.3)(t)
		if t >= on && t < off {
			s.bass = 0.4
		}
		return s
	})
	assert.Less(t, atTime(outs, on-frame).Bass, 0.05)
	assert.InDelta(t, 1, atTime(outs, on+time.Second).Bass, 0.01)
	assert.Less(t, atTime(outs, off+2*frame).Bass, 0.05, "it falls as soon as the note stops")
}

func TestEnergyIsHighForLoudBassyBusyMusic(t *testing.T) {
	change := 15 * time.Second
	outs := play(30*time.Second, sections([]time.Duration{change}, groove, breakdown))

	assert.Greater(t, atTime(outs, change-frame).Energy, 0.8)
	assert.Less(t, last(outs).Energy, 0.4)
	assert.Greater(t, atTime(outs, change+time.Second).Energy, last(outs).Energy+0.1, "it moves over seconds, not at once")
}

func TestMusicAfterALongSilenceIsMeasuredAfresh(t *testing.T) {
	// A loud song, a gap, then a much quieter one.
	stop, start := 5*time.Second, 8*time.Second
	outs := play(11*time.Second, sections([]time.Duration{stop, start}, steady(0.3), silence, steady(0.03)))
	require.False(t, atTime(outs, start-frame).Audible)
	assert.Greater(t, atTime(outs, start+time.Second).Loudness, 0.9, "the quiet song is not compared with the loud one")
}

func TestShortPauseKeepsTheLoudnessReference(t *testing.T) {
	stop, start := 5*time.Second, 6*time.Second
	outs := play(9*time.Second, sections([]time.Duration{stop, start}, steady(0.3), silence, steady(0.03)))
	assert.InDelta(t, 1.0/3, last(outs).Loudness, 0.05, "a one-second pause is still the same music")
}

func TestNothingHappensInSilence(t *testing.T) {
	outs := play(5*time.Second, func(t time.Duration) sound {
		return sound{kick: 0.5, hat: 0.5} // onsets reported, but no sound to speak of
	})
	for _, m := range outs {
		require.False(t, m.out.Beat || m.out.Kick > 0 || m.out.Hat > 0 || m.out.Section || m.out.Drop > 0, "at %v", m.at)
	}
}

func TestAnIdleInputsNoiseStaysSilence(t *testing.T) {
	// A song, then minutes of an input's hiss with nothing playing: about
	// -75 dBFS, below the default silence level.
	hiss := func(time.Duration) sound { return sound{level: 1e-4, bass: 1e-4, air: 1e-4} }
	stop, total := 5*time.Second, 5*time.Minute
	song := sections([]time.Duration{stop}, steady(0.3), hiss)

	outs := play(total, song)
	for _, m := range outs[int((stop+3*time.Second)/frame):] { // once the song's loudness has faded
		require.False(t, m.out.Audible || m.out.NewMusic, "at %v", m.at)
		require.Less(t, m.out.Loudness, 0.05, "at %v", m.at)
	}

	// With the silence level below the hiss, the hiss is taken for quiet
	// music once the song is forgotten: what the setting is there to stop.
	lower := options(func(o *Options) { o.SilenceDB = -100 })
	assert.True(t, last(play(total, song, lower)).Audible)
}

func TestQuietMusicAboveTheSilenceLevelIsHeard(t *testing.T) {
	outs := play(5*time.Second, steady(0.003)) // about -50 dBFS
	assert.True(t, last(outs).Audible)
	assert.Greater(t, last(outs).Loudness, 0.9, "measured against itself, not the silence level")
}

func TestKicksBetweenTheBeatsAreOffBeat(t *testing.T) {
	// Once the groove is established, an extra kick lands halfway between
	// two beats every other bar.
	extra := func(t time.Duration) bool {
		return t > beats(16) && every(t-beats(2.5), beats(8))
	}
	outs := play(beats(64), func(t time.Duration) sound {
		s := groove(t)
		if extra(t) {
			s.kick, s.bass = 1.5, 0.5
		}
		return s
	})
	on, off := 0, 0
	for _, m := range outs {
		if !m.out.Beat || m.at < beats(16) {
			continue
		}
		if extra(m.at) {
			off++
			assert.True(t, m.out.OffBeat, "the kick at %v is between beats", m.at)
		} else {
			on++
			assert.False(t, m.out.OffBeat, "the kick at %v is on the beat", m.at)
		}
	}
	assert.GreaterOrEqual(t, off, 5)
	assert.Greater(t, on, 40)
}

// kickStrengths is the strength each kick reaches (it may grow over its
// first frames).
func kickStrengths(outs []moment) []float64 {
	var strengths []float64
	for i, m := range outs {
		if !m.out.Beat {
			continue
		}
		reached := 0.0
		for _, later := range outs[i:min(i+kickRiseFrames, len(outs))] {
			reached = max(reached, later.out.Kick)
		}
		strengths = append(strengths, reached)
	}
	return strengths
}

func TestKickOverAHeldBassNoteIsAsStrongAsTheBassItLifts(t *testing.T) {
	// An 808 line holds the bass at half its peak; each kick lifts it to the
	// peak, but with a blunted onset, a different amount each time.
	outs := play(beats(32), func(t time.Duration) sound {
		s := sound{level: 0.3, bass: 0.25, air: 0.05, centroid: 0.55}
		if phase := t % beatPeriod; phase < 4*frame {
			s.bass = 0.5
			if phase < frame {
				s.kick = 0.35 + 0.3*float64((t/beatPeriod)%3) // 0.35, 0.65, 0.95
			}
		}
		return s
	})
	strengths := kickStrengths(outs)
	require.Greater(t, len(strengths), 25)
	for _, strength := range strengths[4:] {
		assert.Greater(t, strength, 0.9, "every kick lifts the bass as far, so every kick is a full one")
	}
}

func TestBluntOnsetThatBarelyLiftsTheBassIsAWeakKick(t *testing.T) {
	// Notes of a loud bass line: small onsets, the bass hardly moving.
	outs := play(beats(32), func(t time.Duration) sound {
		s := sound{level: 0.3, bass: 0.45, air: 0.05, centroid: 0.55}
		if phase := t % beatPeriod; phase < 4*frame {
			s.bass = 0.5
			if phase < frame {
				s.kick = 0.35
			}
		}
		return s
	})
	strengths := kickStrengths(outs)
	require.NotEmpty(t, strengths, "test setup: the notes register as kicks")
	for _, strength := range strengths[4:] {
		assert.Less(t, strength, 0.6)
	}
}

func TestOptionsAreUsedAsGiven(t *testing.T) {
	a := NewAnalyzer(options(func(o *Options) { o.MinBeatStrength = 0 }))
	assert.Zero(t, a.kick.minStrength, "0 ignores no kick: it must not become the default")

	assert.Panics(t, func() { NewAnalyzer(Options{}) }, "an empty Options is a mistake, not the defaults")
}
