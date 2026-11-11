package replay

import (
	"bytes"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/recording"
	"github.com/cybre/yeelight-music-sync/internal/tuning"
)

const frame = 21333 * time.Microsecond

var start = time.Unix(1000, 0)

// withEvents is a 40 s result with colour changes and detected drops at the
// given seconds.
func withEvents(changes, drops []float64, marks ...recording.Mark) Result {
	r := Result{Name: "test", Start: start, Marks: marks}
	at := func(ts []float64, t time.Duration) bool {
		for _, x := range ts {
			if d := time.Duration(x * float64(time.Second)); t <= d && d < t+frame {
				return true
			}
		}
		return false
	}
	for t := time.Duration(0); t < 40*time.Second; t += frame {
		var f controller.ReplayFrame
		f.Light.Change = at(changes, t)
		if at(drops, t) {
			f.Music.Drop = 1
		}
		r.Features = append(r.Features, dsp.Features{Timestamp: start.Add(t), FrameDuration: frame})
		r.Frames = append(r.Frames, f)
	}
	return r
}

func TestDropMarksAreScoredAgainstDetectedDrops(t *testing.T) {
	r := withEvents(nil, []float64{5.5, 11.9, 25, 30.2},
		recording.Mark{T: 5, Label: "drop"},    // detected 0.5 s later
		recording.Mark{T: 10, Label: "drop"},   // detected 1.9 s later: still in time
		recording.Mark{T: 18, Label: "drop"},   // nothing near: missed
		recording.Mark{T: 30, Label: "drop"},   // detected 0.2 s later
		recording.Mark{T: 30.5, Label: "drop"}, // the same detection can't count twice
	)
	s := r.Summarize()

	require.Len(t, s.Marks, 5)
	matched := []bool{}
	for _, m := range s.Marks {
		matched = append(matched, m.Matched)
	}
	assert.Equal(t, []bool{true, true, false, true, false}, matched)
	assert.InDelta(t, 0.5, s.Marks[0].Offset, 0.03)
	assert.InDelta(t, 1.9, s.Marks[1].Offset, 0.03)
	assert.InDelta(t, 0.2, s.Marks[3].Offset, 0.03)
	assert.Len(t, s.FalseDrops, 1, "the drop at 25 s has no mark")
	assert.InDelta(t, 25, s.FalseDrops[0], 0.03)

	assert.Equal(t, 3, s.Score.DropsHit)
	assert.Equal(t, 5, s.Score.DropMarks)
	assert.Equal(t, 1, s.Score.FalseDrops)
	assert.InDelta(t, 0.5, s.Score.DropDelay, 0.03, "the median of 0.5, 1.9 and 0.2 s")
}

func TestScoreCountsOtherMarksAndBeats(t *testing.T) {
	r := withEvents([]float64{10, 20}, []float64{5.2, 30.6},
		recording.Mark{T: 5, Label: "drop"},   // detected 0.2 s later
		recording.Mark{T: 30, Label: "drop"},  // detected 0.6 s later
		recording.Mark{T: 9, Label: "build"},  // colour change a second later
		recording.Mark{T: 35, Label: "build"}, // none near
	)
	for i := range r.Frames {
		r.Frames[i].Music.Beat = i%20 == 0
	}
	sc := r.Summarize().Score
	assert.Equal(t, Score{DropsHit: 2, DropMarks: 2, DropDelay: sc.DropDelay, OthersHit: 1, OtherMarks: 2, BeatsPerMinute: sc.BeatsPerMinute}, sc)
	assert.InDelta(t, 0.4, sc.DropDelay, 0.03, "an even number: the mean of the middle two")
	assert.InDelta(t, 60/(20*frame.Seconds()), sc.BeatsPerMinute, 1)

	assert.Zero(t, Result{}.Summarize().Score)
}

func TestMedian(t *testing.T) {
	assert.Zero(t, median(nil))
	assert.Equal(t, 2.0, median([]float64{3, 1, 2}))
	assert.Equal(t, 2.5, median([]float64{4, 1, 3, 2}))
}

func TestDropMarksIgnoreColourChanges(t *testing.T) {
	// A colour change right on the mark is a phrase change, not a detected drop.
	s := withEvents([]float64{5}, nil, recording.Mark{T: 5, Label: "drop"}).Summarize()
	assert.False(t, s.Marks[0].Matched)
}

func TestOtherMarksAreScoredAgainstColourChanges(t *testing.T) {
	s := withEvents([]float64{5, 7, 10.2}, []float64{20},
		recording.Mark{T: 5.3, Label: "mark"}, // a change 0.3 s before (and 1.7 s after): the nearest counts
		recording.Mark{T: 13, Label: "mark"},  // nothing from -1 s to +4 s
	).Summarize()
	require.Len(t, s.Marks, 2)
	assert.True(t, s.Marks[0].Matched)
	assert.InDelta(t, -0.3, s.Marks[0].Offset, 0.03)
	assert.False(t, s.Marks[1].Matched)
	assert.Len(t, s.FalseDrops, 1, "drops with no drop mark are false, whatever other marks there are")
}

func TestTextSummaryReportsMissedAndFalseDrops(t *testing.T) {
	a := withEvents(nil, []float64{5.4}, recording.Mark{T: 5, Label: "drop"}).Summarize()
	b := withEvents(nil, []float64{30}, recording.Mark{T: 7, Label: "drop"}).Summarize()
	var out bytes.Buffer
	WriteText(&out, []Summary{a, b})

	text := out.String()
	assert.Contains(t, text, "detected +0.4")
	assert.Contains(t, text, "0:07.0  MISSED")
	assert.Contains(t, text, "false drops 1 0:30.0")
	assert.Contains(t, text, "drops       1/2 detected, 1 false")
}

// kickAudio records d of synthetic music: a kick drum (a decaying 50 Hz
// burst) every 469 ms (128 bpm) over quiet noise.
func kickAudio(t *testing.T, d time.Duration) recording.Recording {
	t.Helper()
	const rate, block = 48000, 1024
	path := filepath.Join(t.TempDir(), "kicks")
	rec, err := recording.Create(path, recording.Details{SampleRate: rate, FrameSize: block})
	require.NoError(t, err)
	period := 60.0 / 128
	samples := int(d.Seconds() * rate)
	noise := uint32(1)
	mono := make([]float64, block)
	for b := 0; (b+1)*block <= samples; b++ {
		for j := range mono {
			tSec := float64(b*block+j) / rate
			sinceKick := math.Mod(tSec, period)
			noise = noise*1664525 + 1013904223
			mono[j] = 0.02*(float64(noise>>16)/32768-1) + 0.8*math.Exp(-sinceKick/0.05)*math.Sin(2*math.Pi*50*sinceKick)
		}
		rec.Audio(mono, int64(b), start.Add(time.Duration(b+1)*block*time.Second/rate))
	}
	require.NoError(t, rec.Close())
	loaded, err := recording.Load(path)
	require.NoError(t, err)
	return loaded
}

func TestReplayFromAudio(t *testing.T) {
	rec := kickAudio(t, 16*time.Second)
	features := Analyze(rec)
	require.Len(t, features, len(rec.Audio)/rec.FrameSize)
	assert.Equal(t, rec.Started.Add(time.Duration(rec.FrameSize)*time.Second/time.Duration(rec.SampleRate)), features[0].Timestamp,
		"blocks are timestamped at their end, as live")

	s := Run("kicks", rec, features, tuning.Default()).Summarize()
	assert.InDelta(t, 16, s.Duration, 0.1)
	assert.InDelta(t, 34, s.Beats, 3, "one beat per kick")
	assert.InDelta(t, 128, s.Tempo, 2)
	assert.GreaterOrEqual(t, s.ColourChanges, 1)
}

func TestReplayUsesTheSettings(t *testing.T) {
	rec := kickAudio(t, 16*time.Second)
	features := Analyze(rec)
	brightest := func(s tuning.Settings) int {
		top := 0
		for _, f := range Run("kicks", rec, features, s).Frames {
			top = max(top, f.Shown.Brightness)
		}
		return top
	}
	flat := tuning.Default()
	flat.Punch = 0
	assert.Greater(t, brightest(tuning.Default()), brightest(flat)+20, "without punch the kicks don't flash")
}
