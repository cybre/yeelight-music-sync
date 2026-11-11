package patterns

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const period128 = 60 * time.Second / 128 // ≈469 ms

// beatsAt places onsets of the given strength every period during [from, to),
// keyed by frame index.
func beatsAt(period, from, to time.Duration, strength float64) map[int]float64 {
	beats := make(map[int]float64)
	for t := from; t < to; t += period {
		beats[int(math.Round(float64(t)/float64(frame)))] = strength
	}
	return beats
}

func merge(maps ...map[int]float64) map[int]float64 {
	out := make(map[int]float64)
	for _, m := range maps {
		for k, v := range m {
			out[k] = max(out[k], v)
		}
	}
	return out
}

type tickLog struct {
	frame int
	tick  clockTick
	bpm   float64
}

// simulate feeds the tracker frame by frame and records every clock tick.
func simulate(total time.Duration, onsets map[int]float64) []tickLog {
	tr := tempoTracker{phraseBeats: 16}
	start := time.Unix(0, 0)
	var ticks []tickLog
	for i := range int(total / frame) {
		strength, detected := onsets[i]
		tick := tr.update(start.Add(time.Duration(i)*frame), detected, strength)
		if tick.beat {
			ticks = append(ticks, tickLog{frame: i, tick: tick, bpm: tr.bpm()})
		}
	}
	return ticks
}

func TestTempoLocksOnSteadyKicks(t *testing.T) {
	ticks := simulate(10*time.Second, beatsAt(period128, 0, 10*time.Second, 1))

	require.NotEmpty(t, ticks)
	assert.InDelta(t, 128, ticks[len(ticks)-1].bpm, 1.5)
	assert.True(t, ticks[0].tick.phraseStart, "the first clock beat starts a phrase")
}

func TestStrayOnsetsDoNotMoveTheClock(t *testing.T) {
	kicks := beatsAt(period128, 0, 12*time.Second, 1)
	strays := beatsAt(period128, period128*27/100, 12*time.Second, 0.3) // weaker offbeats

	ticks := simulate(12*time.Second, merge(kicks, strays))

	require.NotEmpty(t, ticks)
	assert.InDelta(t, 128, ticks[len(ticks)-1].bpm, 1.5)
	for _, tk := range ticks {
		_, onKick := kicks[tk.frame]
		assert.True(t, onKick, "clock ticked at frame %d, which is not a kick", tk.frame)
	}
}

func TestMissedKicksAreFilledIn(t *testing.T) {
	all := beatsAt(period128, 0, 16*time.Second, 1)
	detected := make(map[int]float64)
	for i, t0 := 0, time.Duration(0); t0 < 16*time.Second; i, t0 = i+1, t0+period128 {
		if t0 > 4*time.Second && i%4 == 3 {
			continue // drop every 4th kick once the clock is running
		}
		detected[int(math.Round(float64(t0)/float64(frame)))] = 1
	}
	require.Less(t, len(detected), len(all))

	ticks := simulate(16*time.Second, detected)

	// Once running, the clock should tick for every kick, detected or not.
	require.NotEmpty(t, ticks)
	expected := 0
	for f := range all {
		if f >= ticks[0].frame {
			expected++
		}
	}
	assert.InDelta(t, expected, len(ticks), 1)
}

func TestPhrasesAreSixteenBeats(t *testing.T) {
	ticks := simulate(40*time.Second, beatsAt(period128, 0, 40*time.Second, 1))

	var starts []int
	for i, tk := range ticks {
		if tk.tick.phraseStart {
			starts = append(starts, i)
		}
		assert.Equal(t, i%16, tk.tick.beatInPhrase)
	}
	require.GreaterOrEqual(t, len(starts), 4)
	for i := 1; i < len(starts); i++ {
		assert.Equal(t, 16, starts[i]-starts[i-1])
	}
}

func TestBreakdownRestartsPhraseOnNextBeat(t *testing.T) {
	resume := 14 * time.Second
	onsets := merge(beatsAt(period128, 0, 10*time.Second, 1), beatsAt(period128, resume, 20*time.Second, 1))
	firstResumed := int(math.Round(float64(resume) / float64(frame)))
	clockStops := int((10*time.Second + clockGapPeriods*period128) / frame)

	ticks := simulate(20*time.Second, onsets)

	var restart *tickLog
	for i := range ticks {
		tk := ticks[i]
		assert.False(t, tk.frame > clockStops+1 && tk.frame < firstResumed,
			"clock should stop during the breakdown (ticked at frame %d)", tk.frame)
		if restart == nil && tk.frame >= firstResumed {
			restart = &ticks[i]
		}
	}
	require.NotNil(t, restart)
	assert.Equal(t, firstResumed, restart.frame, "clock should restart on the first beat after the breakdown")
	assert.True(t, restart.tick.phraseStart, "the drop starts a new phrase")
}

func TestOneBarStopKeepsThePhrase(t *testing.T) {
	// Kicks stop for one bar (4 beats) after 10 s, then continue.
	// Stop on the beat grid, so the kicks resume exactly one bar later.
	stop := 22 * period128
	resume := stop + 4*period128
	onsets := merge(beatsAt(period128, 0, stop, 1), beatsAt(period128, resume, 20*time.Second, 1))
	resumeFrame := int(math.Round(float64(resume) / float64(frame)))

	ticks := simulate(20*time.Second, onsets)

	// A filled-in beat is only emitted once its window has closed, so it can be
	// logged up to clockTolerance of a period late.
	slack := clockTolerance*float64(period128)/float64(frame) + 1
	for i := 1; i < len(ticks); i++ {
		gap := ticks[i].frame - ticks[i-1].frame
		assert.InDelta(t, float64(period128)/float64(frame), gap, slack, "clock should keep ticking through the stop")
		if ticks[i].frame == resumeFrame {
			assert.False(t, ticks[i].tick.phraseStart, "a one-bar stop must not start a new phrase")
		}
		assert.Equal(t, (ticks[i-1].tick.beatInPhrase+1)%16, ticks[i].tick.beatInPhrase)
	}
}

func onsetTimes(period, total time.Duration) []time.Time {
	var out []time.Time
	for f := range beatsAt(period, 0, total, 1) {
		out = append(out, time.Unix(0, 0).Add(time.Duration(f)*frame))
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return out
}

// estimatePeriod is the beat period found in onsets, 0 if none.
func estimatePeriod(onsets []time.Time) time.Duration {
	var h onsetHistory
	for _, at := range onsets {
		h.add(at)
	}
	return h.period()
}

func bpmOf(p time.Duration) float64 { return time.Minute.Seconds() / p.Seconds() }

func TestEstimatePeriod(t *testing.T) {
	assert.InDelta(t, 128, bpmOf(estimatePeriod(onsetTimes(period128, 8*time.Second))), 1.5)
	assert.InDelta(t, 174, bpmOf(estimatePeriod(onsetTimes(time.Minute/174, 8*time.Second))), 1.5)
	// 90 bpm must not be mistaken for 180 bpm (half its period is in range).
	assert.InDelta(t, 90, bpmOf(estimatePeriod(onsetTimes(time.Minute/90, 8*time.Second))), 1.5)
}

func TestEstimatePeriodNeverLocksToAWrongTempo(t *testing.T) {
	// Half-time kicks (64 bpm, below the range): either no estimate yet, or 128.
	if p := estimatePeriod(onsetTimes(period128*2, 8*time.Second)); p != 0 {
		assert.InDelta(t, 128, bpmOf(p), 1.5)
	}

	// Irregular onsets: no estimate.
	start := time.Unix(0, 0)
	var onsets []time.Time
	for _, ms := range []int{0, 310, 1020, 1190, 1950, 2600, 2830, 3700, 4010, 4900} {
		onsets = append(onsets, start.Add(time.Duration(ms)*time.Millisecond))
	}
	assert.Zero(t, estimatePeriod(onsets))
}

func TestRunningClockNeedsAgreementToChangeTempo(t *testing.T) {
	tr := tempoTracker{phraseBeats: 16, period: period128, running: true, confirmed: true}
	wrong := time.Minute / 150

	tr.adoptPeriod(wrong)
	tr.adoptPeriod(wrong)
	assert.Equal(t, period128, tr.period, "two stray estimates must not change a running tempo")

	refined := period128 + 5*time.Millisecond
	tr.adoptPeriod(refined)
	assert.Equal(t, refined, tr.period, "a small refinement applies at once")

	for range periodChangeVotes {
		tr.adoptPeriod(wrong)
	}
	assert.Equal(t, wrong, tr.period, "a consistently different tempo is adopted")

	stopped := tempoTracker{phraseBeats: 16, period: period128}
	stopped.adoptPeriod(wrong)
	assert.Equal(t, wrong, stopped.period, "while the clock is stopped, estimates apply directly")
}

func TestNewSongAfterGapGetsItsOwnTempo(t *testing.T) {
	period90 := time.Minute / 90
	resume := 15 * time.Second // 5 s of silence: longer than two bars at 128 bpm
	onsets := merge(beatsAt(period128, 0, 10*time.Second, 1), beatsAt(period90, resume, 25*time.Second, 1))
	newKicks := beatsAt(period90, resume, 25*time.Second, 1)

	ticks := simulate(25*time.Second, onsets)

	var restart *tickLog
	for i := range ticks {
		if ticks[i].frame >= int(resume/frame) {
			restart = &ticks[i]
			break
		}
	}
	require.NotNil(t, restart)
	assert.True(t, restart.tick.phraseStart, "the new song's first kick starts a phrase")

	// Within ~8 s the clock follows the new song: 90 bpm, ticking on its kicks.
	settled := int((resume + 8*time.Second) / frame)
	for _, tk := range ticks {
		if tk.frame < settled {
			continue
		}
		assert.InDelta(t, 90, tk.bpm, 1.5)
		_, onKick := newKicks[tk.frame]
		assert.True(t, onKick, "tick at frame %d is not on the new song's kicks", tk.frame)
	}
}

func TestNewSongAfterShortGapRelocks(t *testing.T) {
	// 2 s between songs: shorter than two bars, so the clock keeps running
	// and must re-lock to the new song's tempo and kicks on its own.
	period90 := time.Minute / 90
	resume := 12 * time.Second
	onsets := merge(beatsAt(period128, 0, 10*time.Second, 1), beatsAt(period90, resume, 32*time.Second, 1))
	newKicks := beatsAt(period90, resume, 32*time.Second, 1)

	ticks := simulate(32*time.Second, onsets)

	settled := int((resume + 12*time.Second) / frame)
	checked := 0
	for _, tk := range ticks {
		if tk.frame < settled {
			continue
		}
		checked++
		assert.InDelta(t, 90, tk.bpm, 1.5)
		_, onKick := newKicks[tk.frame]
		assert.True(t, onKick, "tick at frame %d is not on the new song's kicks", tk.frame)
	}
	assert.Greater(t, checked, 5)
}

func TestFillsDoNotRephaseTheClock(t *testing.T) {
	kicks := beatsAt(period128, 0, 20*time.Second, 1)
	// Strong double-time hits between kicks for 2 s (a fill), as in real songs.
	fill := beatsAt(period128/2, 8*time.Second+period128/2, 10*time.Second, 1)

	ticks := simulate(20*time.Second, merge(kicks, fill))

	for _, tk := range ticks {
		if tk.frame < int(4*time.Second/frame) {
			continue
		}
		_, onKick := kicks[tk.frame]
		assert.True(t, onKick, "clock ticked off the kicks at frame %d", tk.frame)
	}
}

func TestClockRelocksWhenKicksShiftHalfABeat(t *testing.T) {
	// The next song has the same tempo, but its kicks land half a beat off the
	// old grid, so they never fall in the clock's window by chance.
	resume := 26*period128 + period128/2 // the old grid has kicks at whole multiples of period128
	kicks := beatsAt(period128, resume, 25*time.Second, 1)
	onsets := merge(beatsAt(period128, 0, 10*time.Second, 1), kicks)

	ticks := simulate(25*time.Second, onsets)

	settled := int((resume + 4*time.Second) / frame)
	checked := 0
	for _, tk := range ticks {
		if tk.frame < settled {
			continue
		}
		checked++
		_, onKick := kicks[tk.frame]
		assert.True(t, onKick, "tick at frame %d is not on the new kicks", tk.frame)
	}
	assert.Greater(t, checked, 10)
}
