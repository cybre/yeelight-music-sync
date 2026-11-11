package patterns

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func drops(outs []moment) []time.Duration {
	return when(outs, func(o Output) bool { return o.Drop > 0 })
}

// beats is the given number of beats.
func beats(n float64) time.Duration { return time.Duration(n * float64(beatPeriod)) }

func TestBassReturningAfterABreakdownIsADrop(t *testing.T) {
	down, back := beats(20), beats(40)
	outs := play(beats(60), sections([]time.Duration{down, back}, groove, breakdown, groove))

	got := drops(outs)
	require.Len(t, got, 1, "none in the grooves, none in the breakdown")
	assert.GreaterOrEqual(t, got[0], back)
	assert.Less(t, got[0], back+3*frame, "on the first kick, as its bass arrives")
	assert.InDelta(t, 1, atTime(outs, got[0]).Drop, 0.01, "after a long breakdown the drop is a full one")
	assert.Greater(t, atTime(outs, got[0]).Energy, 0.7, "a drop is intense from its first kick")
}

func TestKicksAtTheStartAreNotDrops(t *testing.T) {
	// The music starts with kicks after a moment of silence: there is no
	// history to say the bass was away.
	start := 500 * time.Millisecond
	assert.Empty(t, drops(play(20*time.Second, sections([]time.Duration{start}, silence, from(start, groove)))))
}

// gap is the groove with the kicks and bass left out for the given beats.
func gap(first, count float64) song {
	return func(t time.Duration) sound {
		if t >= beats(first) && t < beats(first+count) {
			s := groove(t)
			s.kick, s.bass = 0, 0.002
			return s
		}
		return groove(t)
	}
}

func TestMissingOneKickIsNotADrop(t *testing.T) {
	assert.Empty(t, drops(play(beats(48), gap(24, 1))))
}

func TestShortBreakIsAWeakDrop(t *testing.T) {
	outs := play(beats(48), gap(24, 4))
	got := drops(outs)
	require.Len(t, got, 1)
	assert.InDelta(t, float64(beats(28)), float64(got[0]), float64(3*frame))
	strength := atTime(outs, got[0]).Drop
	assert.Greater(t, strength, 0.39)
	assert.Less(t, strength, 0.7, "four beats without bass is not a breakdown")
}

func TestHalfTimeKicksAreNotDrops(t *testing.T) {
	// A kick every other beat, the bass falling silent between them.
	outs := play(beats(64), func(t time.Duration) sound {
		s := groove(t)
		if (t/beatPeriod)%2 == 1 {
			s.kick, s.bass = 0, 0.05
		}
		return s
	})
	require.Greater(t, len(when(outs, func(o Output) bool { return o.Beat })), 25)
	assert.Empty(t, drops(outs))
}

func TestFaintBassAfterABreakIsNotADrop(t *testing.T) {
	// Loud music without bass, then a soft bass note with a kick's onset.
	hit := 10 * time.Second
	outs := play(12*time.Second, func(t time.Duration) sound {
		s := steady(0.5)(t)
		if t >= hit && t < hit+4*frame {
			s.bass = 0.05
			if t < hit+frame {
				s.kick = 1.5
			}
		}
		return s
	})
	require.NotEmpty(t, when(outs, func(o Output) bool { return o.Beat }), "test setup: the note is a kick")
	assert.Empty(t, drops(outs))
}

func TestDropCooldown(t *testing.T) {
	// Two breaks of four beats, the second starting two beats after the first ends.
	outs := play(beats(60), func(t time.Duration) sound {
		for _, first := range []float64{24, 30} {
			if t >= beats(first) && t < beats(first+4) {
				return gap(first, 4)(t)
			}
		}
		return groove(t)
	})
	got := drops(outs)
	require.Len(t, got, 1, "the second return comes %v after the first", beats(6))
	assert.Less(t, got[0], beats(29))

	// With no cooldown both count.
	outs = play(beats(60), func(t time.Duration) sound {
		for _, first := range []float64{24, 30} {
			if t >= beats(first) && t < beats(first+4) {
				return gap(first, 4)(t)
			}
		}
		return groove(t)
	}, options(func(o *Options) { o.DropCooldown = time.Millisecond }))
	assert.Len(t, drops(outs), 2)
}

func TestPhrasesCountFromTheDrop(t *testing.T) {
	// The kicks come back off the old grid, half a beat late.
	down, back := beats(20), beats(40.5)
	outs := play(beats(110), sections([]time.Duration{down, back}, groove, breakdown, from(back, groove)), options(func(o *Options) { o.PhraseBeats = 16 }))
	got := drops(outs)
	require.Len(t, got, 1)

	starts := when(outs, func(o Output) bool { return o.PhraseStart })
	var after []time.Duration
	for _, s := range starts {
		if s > back+beats(1) {
			after = append(after, s)
		}
	}
	require.NotEmpty(t, after)
	for _, s := range after {
		n := float64(s-back) / float64(beatPeriod)
		assert.InDelta(t, 0, math.Mod(n+0.5, 16)-0.5, 0.2, "phrase start %v is %.1f beats after the drop", s, n)
	}
}
