package patterns

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newDetector() *onsetDetector {
	return &onsetDetector{threshold: 3, floor: 0.12, minGap: 100 * time.Millisecond, memory: 2 * time.Second, minStrength: 0.15}
}

type hit struct {
	frame    int
	strength float64
	started  bool
}

// detect feeds flux frame by frame and returns the hits reported.
func detect(d *onsetDetector, flux []float64) []hit {
	var hits []hit
	for i, f := range flux {
		if s, started := d.step(f, frame); s > 0 {
			hits = append(hits, hit{i, s, started})
		}
	}
	return hits
}

// pulses is n frames of quiet with the given flux at the given frames.
func pulses(n int, at map[int]float64) []float64 {
	flux := make([]float64, n)
	for i := range flux {
		flux[i] = 0.01
	}
	for i, v := range at {
		flux[i] = v
	}
	return flux
}

func TestEachHitIsReportedOnce(t *testing.T) {
	hits := detect(newDetector(), pulses(100, map[int]float64{20: 1.5, 45: 1.5, 70: 1.5}))
	require.Len(t, hits, 3)
	for i, h := range hits {
		assert.Equal(t, 20+25*i, h.frame)
		assert.True(t, h.started)
		assert.InDelta(t, 1, h.strength, 0.05, "equal hits are all full strength")
	}
}

func TestAttackAcrossTwoFramesGrowsTheHit(t *testing.T) {
	hits := detect(newDetector(), pulses(60, map[int]float64{20: 0.5, 21: 1.0}))
	require.Len(t, hits, 2, "one hit, reported in both frames of its attack")
	assert.True(t, hits[0].started)
	assert.False(t, hits[1].started, "the second frame is the same hit")
	assert.Greater(t, hits[1].strength, hits[0].strength)
	assert.InDelta(t, 1, hits[1].strength, 0.01)
}

func TestHitsAreGradedAgainstRecentOnes(t *testing.T) {
	hits := detect(newDetector(), pulses(120, map[int]float64{20: 1.6, 45: 1.6, 70: 0.8, 95: 1.6}))
	require.Len(t, hits, 4)
	// Half as strong as the hits before it, whose bar has faded a little.
	assert.InDelta(t, 0.6, hits[2].strength, 0.1)
	assert.InDelta(t, 1, hits[3].strength, 0.05)
}

func TestFaintHitsAreNotFullStrength(t *testing.T) {
	// The only hits there are, but faint: ticks in a quiet passage.
	hits := detect(newDetector(), pulses(100, map[int]float64{20: 0.3, 45: 0.3, 70: 0.3}))
	require.Len(t, hits, 3)
	for _, h := range hits {
		assert.Less(t, h.strength, 0.5)
	}
}

func TestSecondOnsetRightAfterAHitIsPartOfIt(t *testing.T) {
	hits := detect(newDetector(), pulses(60, map[int]float64{20: 1.5, 23: 1.2}))
	assert.Len(t, hits, 1, "64 ms later is too soon to be another hit")
}

func TestMuchStrongerOnsetTakesOverAGraceNote(t *testing.T) {
	// A faint lead-in, then the real kick 64 ms later.
	hits := detect(newDetector(), pulses(60, map[int]float64{20: 0.3, 23: 2.4}))
	require.Len(t, hits, 2)
	assert.True(t, hits[0].started)
	assert.False(t, hits[1].started, "the kick replaces the lead-in rather than being a second hit")
	assert.Equal(t, 23, hits[1].frame)
	assert.InDelta(t, 1, hits[1].strength, 0.01)
}

func TestSteadyRoarHasNoHits(t *testing.T) {
	flux := make([]float64, 200)
	for i := range flux {
		flux[i] = 0.3 + 0.05*float64(i%3) // busy, but nothing stands out
	}
	hits := detect(newDetector(), flux)
	for _, h := range hits {
		assert.Less(t, h.frame, 30, "only while the average is still settling")
	}
}
