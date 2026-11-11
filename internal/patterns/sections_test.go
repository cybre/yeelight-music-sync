package patterns

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sectionChanges(outs []moment) []time.Duration {
	return when(outs, func(o Output) bool { return o.Section })
}

// fuller is the groove with a snare on every other beat, more treble and
// more level: a chorus to the groove's verse.
func fuller(t time.Duration) sound {
	s := groove(t)
	s.level, s.air, s.centroid = 0.6, 0.3, 0.68
	if every(t+beatPeriod, 2*beatPeriod) {
		s.snare = 1.2
	}
	if every(t+beatPeriod/4, beatPeriod/2) {
		s.hat = 1
	}
	return s
}

func TestSteadyMusicHasNoSectionChanges(t *testing.T) {
	outs := play(60*time.Second, groove)
	for _, at := range sectionChanges(outs) {
		assert.Less(t, at, 10*time.Second, "only while the music is first being sized up")
	}
}

func TestFullerMusicIsANewSection(t *testing.T) {
	change := beats(48)
	outs := play(beats(96), sections([]time.Duration{change}, groove, fuller))

	var got []time.Duration
	for _, at := range sectionChanges(outs) {
		if at > 10*time.Second {
			got = append(got, at)
		}
	}
	require.Len(t, got, 1, "one change, not one for every second the averages take to catch up")
	assert.Greater(t, got[0], change)
	assert.Less(t, got[0], change+3*time.Second)
	// It lands on a kick: two frames after it starts, once the kick is known
	// not to be a drop.
	assert.InDelta(t, float64(2*frame), float64(got[0]%beatPeriod), float64(frame))
	assert.Empty(t, drops(outs), "the bass never left")
}

func TestMusicTrailingOffIsNotANewSection(t *testing.T) {
	// The hi-hats stop and the level eases by 4 dB: the end of a phrase.
	change := beats(48)
	quieter := func(t time.Duration) sound {
		s := groove(t)
		s.level, s.hat = 0.19, 0
		return s
	}
	outs := play(beats(96), sections([]time.Duration{change}, groove, quieter))
	for _, at := range sectionChanges(outs) {
		assert.Less(t, at, 10*time.Second)
	}
}

func TestBreakdownIsANewSection(t *testing.T) {
	change := beats(48)
	outs := play(beats(96), sections([]time.Duration{change}, groove, breakdown))
	var got []time.Duration
	for _, at := range sectionChanges(outs) {
		if at > 10*time.Second {
			got = append(got, at)
		}
	}
	require.Len(t, got, 1)
	assert.Greater(t, got[0], change)
	assert.Less(t, got[0], change+5*time.Second)
}

func TestSectionChangesKeepTheirDistance(t *testing.T) {
	// Verse and chorus alternate every four seconds.
	outs := play(60*time.Second, func(t time.Duration) sound {
		if (t/(4*time.Second))%2 == 1 {
			return fuller(t)
		}
		return groove(t)
	})
	got := sectionChanges(outs)
	require.GreaterOrEqual(t, len(got), 3)
	for i := 1; i < len(got); i++ {
		assert.GreaterOrEqual(t, got[i]-got[i-1], DefaultOptions().SectionGap)
	}
}

func TestDropTakesTheChangeFromTheQuietBeforeIt(t *testing.T) {
	// The bass and kicks stop while the rest gets louder and brighter (a
	// build-up); two and a half seconds later they slam back in.
	out, back := beats(48), beats(48)+2500*time.Millisecond
	build := func(t time.Duration) sound {
		return sound{level: 0.6, bass: 0.002, air: 0.3, centroid: 0.7}
	}
	outs := play(beats(80), sections([]time.Duration{out, back}, groove, build, from(back, groove)))

	got := drops(outs)
	require.Len(t, got, 1)
	for _, at := range sectionChanges(outs) {
		assert.False(t, at > out && at < got[0]+5*time.Second, "section change at %v, right around the drop at %v", at, got[0])
	}
}

func TestSteadyClimbIsABuildUp(t *testing.T) {
	// Over ten seconds the treble comes up, the sound brightens and a snare
	// roll speeds up; then the drop.
	start, drop := beats(32), beats(32)+10*time.Second
	riser := func(t time.Duration) sound {
		p := float64(t) / float64(10*time.Second) // 0..1 through the build-up
		s := sound{level: 0.3, bass: 0.002, air: 0.02 + 0.3*p, centroid: 0.5 + 0.2*p}
		if every(t, time.Duration(float64(beatPeriod)/(1+7*p))) {
			s.snare = 1.2
		}
		return s
	}
	outs := play(drop+beats(16), sections([]time.Duration{start, drop}, groove, from(start, riser), from(drop, groove)))

	assert.Less(t, atTime(outs, start).Build, 0.05)
	assert.Greater(t, atTime(outs, drop-frame).Build, 0.6)
	require.NotEmpty(t, drops(outs))
	assert.Zero(t, atTime(outs, drops(outs)[0]).Build, "the drop releases it")
}

func TestShortSwellIsNotABuildUp(t *testing.T) {
	// A two-second crescendo and back, every eight seconds.
	outs := play(60*time.Second, func(t time.Duration) sound {
		s := groove(t)
		if phase := t % (8 * time.Second); phase < 2*time.Second {
			p := float64(phase) / float64(2*time.Second)
			s.level, s.air, s.centroid = 0.3+0.3*p, 0.05+0.25*p, 0.55+0.15*p
		}
		return s
	})
	for _, m := range outs {
		require.Less(t, m.out.Build, 0.2, "at %v", m.at)
	}
}
