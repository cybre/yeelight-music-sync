package patterns

import (
	"math"
	"slices"
	"time"
)

// Tempo tracking turns detected bass beats into a steady beat clock, so the
// lights can follow musical structure (bars, phrases) rather than individual
// onsets, which include strays and misses.
const (
	// Tempo search range, scanned in tempoStep increments.
	minBeatPeriod = 60 * time.Second / 180 // 180 bpm
	maxBeatPeriod = 60 * time.Second / 80  // 80 bpm
	tempoStep     = 2 * time.Millisecond

	tempoHistory    = 8 * time.Second         // onsets used for the estimate
	tempoPairWindow = 2500 * time.Millisecond // onset pairs further apart are not compared
	onsetJitter     = 15 * time.Millisecond   // timing error tolerated when matching (≈ one frame)
	minTempoOnsets  = 5
	// tempoConfidence is the score per onset a candidate needs. Evenly spaced
	// beats score ≈2 per onset; unrelated onsets score far less.
	tempoConfidence = 0.8

	// A detected beat within this share of a period of the predicted beat
	// keeps the clock in phase; others are ignored by the clock.
	clockTolerance = 0.2
	// With no detected beat for this many periods (two 4/4 bars: a breakdown),
	// the clock stops. The next strong beat restarts it as the first beat of a
	// new phrase, so colour changes line up with drops. Shorter gaps, such as a
	// one-bar drum stop or fill, keep the clock and phrase count running.
	clockGapPeriods = 8
	// The clock only (re)starts on a beat at least this strong, so it takes
	// its phase from a kick rather than a weaker offbeat with the same period.
	clockStartStrength = 0.6

	// Once the clock runs, an estimate within periodRefine of the current
	// period refines it at once, but a different tempo is only adopted after
	// periodChangeVotes consecutive estimates agree on it. A few onsets just
	// after a pause (often including a fill) can otherwise produce a wrong
	// tempo that throws the phrase count off.
	periodRefine      = 0.04
	periodChangeVotes = 3

	// rephaseKicks is how many strong kicks in a row, one period apart but
	// off the clock's grid, make the clock re-align to them.
	rephaseKicks = 3
)

type tempoTracker struct {
	phraseBeats int

	onsets onsetHistory
	period time.Duration // 0 until a tempo is found

	candidate      time.Duration // a different tempo seen while running
	candidateVotes int
	// confirmed is false after the clock stopped for a gap: the old period is
	// reused to restart on the next kick, but the music may be a different
	// song, so the first new estimate is accepted without votes.
	confirmed bool

	running   bool
	next      time.Time // predicted time of the next clock beat
	lastOnset time.Time
	count     int       // clock beats since the phrase started
	anchor    time.Time // a drop the next beat is counted from (see phraseFrom)

	// Strong kicks arriving one period apart but off the clock's grid; after
	// rephaseKicks of them the clock re-aligns (see update).
	offGridKicks int
	lastOffGrid  time.Time
}

type clockTick struct {
	beat         bool // a clock beat happened this frame (detected or filled in)
	phraseStart  bool // ... and it is the first beat of a phrase
	beatInPhrase int  // 0-based position of the latest clock beat, -1 if not running
}

// update advances the clock for one frame. detected and strength describe
// the bass onset found in this frame, if any.
func (t *tempoTracker) update(ts time.Time, detected bool, strength float64) clockTick {
	if detected {
		t.lastOnset = ts
		t.onsets.add(ts)
		if p := t.onsets.period(); p > 0 {
			t.adoptPeriod(p)
		}
	}

	if t.period == 0 {
		return clockTick{beatInPhrase: -1}
	}

	if t.running && ts.Sub(t.lastOnset) > clockGapPeriods*t.period {
		// A breakdown or a new song: forget the old beats so they don't mix
		// with the next section's in the tempo estimate.
		t.running = false
		t.onsets.clear()
		t.confirmed = false
	}

	tol := time.Duration(clockTolerance * float64(t.period))
	switch {
	case !t.running:
		if !detected || strength < clockStartStrength {
			return clockTick{beatInPhrase: -1}
		}
		t.running = true
		t.count = 0
		return t.tick(ts)
	case detected && ts.After(t.next.Add(-tol)) && !ts.After(t.next.Add(tol)):
		t.offGridKicks = 0
		return t.tick(ts) // on time: snap the phase to the detected beat
	case detected && strength >= clockStartStrength && t.rephase(ts, tol):
		return t.tick(ts) // the kicks moved (new song, tempo change): follow them
	case ts.After(t.next.Add(tol)):
		return t.tick(t.next) // missed: keep counting at the predicted time
	default:
		return clockTick{beatInPhrase: t.position()}
	}
}

// rephase records a strong kick that missed the clock's window and reports
// whether the clock should re-align to it: after rephaseKicks such kicks in
// a row, each about one period after the previous. Fills and offbeats don't
// keep that spacing, so they can't drag the clock off the beat.
func (t *tempoTracker) rephase(ts time.Time, tol time.Duration) bool {
	gap := ts.Sub(t.lastOffGrid)
	if t.offGridKicks > 0 && gap >= t.period-tol && gap <= t.period+tol {
		t.offGridKicks++
	} else {
		t.offGridKicks = 1
	}
	t.lastOffGrid = ts
	if t.offGridKicks < rephaseKicks {
		return false
	}
	t.offGridKicks = 0
	return true
}

// adoptPeriod applies a new tempo estimate (see periodRefine).
func (t *tempoTracker) adoptPeriod(p time.Duration) {
	if !t.running || !t.confirmed || relativeDiff(p, t.period) <= periodRefine {
		t.period = p
		t.candidateVotes = 0
		t.confirmed = true
		return
	}
	if t.candidateVotes > 0 && relativeDiff(p, t.candidate) <= periodRefine {
		t.candidateVotes++
	} else {
		t.candidate, t.candidateVotes = p, 1
	}
	if t.candidateVotes >= periodChangeVotes {
		t.period = p
		t.candidateVotes = 0
	}
}

func relativeDiff(a, b time.Duration) float64 {
	return math.Abs(float64(a-b)) / float64(b)
}

// phraseFrom makes the clock count its phrases from a drop at at: its next
// beat (or its start, if it isn't running) is numbered from there.
func (t *tempoTracker) phraseFrom(at time.Time) {
	t.anchor = at
}

func (t *tempoTracker) tick(at time.Time) clockTick {
	t.next = at.Add(t.period)
	if !t.anchor.IsZero() {
		t.count = int(math.Round(float64(at.Sub(t.anchor)) / float64(t.period)))
		t.anchor = time.Time{}
	}
	tick := clockTick{beat: true, phraseStart: t.count%t.phraseBeats == 0}
	t.count++
	tick.beatInPhrase = t.position()
	return tick
}

func (t *tempoTracker) position() int {
	if !t.running || t.count == 0 {
		return -1
	}
	return (t.count - 1) % t.phraseBeats
}

// beatPeriod returns the time between beats, or 0 while the clock is not running.
func (t *tempoTracker) beatPeriod() time.Duration {
	if !t.running {
		return 0
	}
	return t.period
}

// bpm returns the tempo, or 0 while the clock is not running.
func (t *tempoTracker) bpm() float64 {
	if !t.running {
		return 0
	}
	return time.Minute.Seconds() / t.period.Seconds()
}

// tempoCandidates is how many beat periods the estimate tries.
const tempoCandidates = int((maxBeatPeriod - minBeatPeriod + tempoStep - 1) / tempoStep)

// onsetHistory is the recent onsets the tempo is estimated from.
type onsetHistory struct {
	at []time.Time
	// fit[i] holds, for onset i and each later onset within tempoPairWindow
	// of it, how well their gap fits each candidate period (see period):
	// tempoCandidates values per pair. A pair's gap never changes, so its
	// fit is worked out once, when the later onset arrives, not again for
	// every estimate.
	fit   [][]float64
	spare [][]float64 // the fit slices of forgotten onsets, to use again
}

// add records an onset at ts and forgets those older than tempoHistory.
func (h *onsetHistory) add(ts time.Time) {
	jitter := onsetJitter.Seconds()
	for i, earlier := range h.at {
		gap := ts.Sub(earlier)
		if gap > tempoPairWindow {
			continue
		}
		for p := minBeatPeriod; p < maxBeatPeriod; p += tempoStep {
			period, fit := p.Seconds(), 0.0
			if n := math.Round(gap.Seconds() / period); n >= 1 {
				miss := (gap.Seconds() - n*period) / jitter
				fit = math.Exp(-miss*miss/2) / n
			}
			h.fit[i] = append(h.fit[i], fit)
		}
	}
	var fit []float64
	if n := len(h.spare); n > 0 {
		fit, h.spare = h.spare[n-1][:0], h.spare[:n-1]
	}
	h.at = append(h.at, ts)
	h.fit = append(h.fit, fit)

	cutoff := ts.Add(-tempoHistory)
	old := 0
	for old < len(h.at) && h.at[old].Before(cutoff) {
		old++
	}
	h.forget(old)
}

// forget drops the n oldest onsets.
func (h *onsetHistory) forget(n int) {
	h.spare = append(h.spare, h.fit[:n]...)
	h.at = slices.Delete(h.at, 0, n)
	h.fit = slices.Delete(h.fit, 0, n)
}

func (h *onsetHistory) clear() {
	h.forget(len(h.at))
}

// period finds the beat period that best explains the onsets. Each
// candidate period scores every pair of nearby onsets by how close their gap
// is to a whole number of periods, weighted by 1/n so a gap of one period
// counts more than a gap of several (which keeps half the true period from
// winning). Periodic offbeats score for the true period too, and half-time
// sections resolve to the tempo in range. Returns 0 if no candidate is
// convincing.
func (h *onsetHistory) period() time.Duration {
	if len(h.at) < minTempoOnsets {
		return 0
	}

	var best time.Duration
	bestScore := 0.0
	candidate := 0
	for p := minBeatPeriod; p < maxBeatPeriod; p += tempoStep {
		score := 0.0
		for _, pairs := range h.fit {
			for k := candidate; k < len(pairs); k += tempoCandidates {
				score += pairs[k]
			}
		}
		if score > bestScore {
			best, bestScore = p, score
		}
		candidate++
	}

	if bestScore < tempoConfidence*float64(len(h.at)) {
		return 0
	}
	return best
}
