package patterns

import (
	"math"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// The terms of a descriptor.
const (
	termLoudness = iota // dB below the loudness reference
	termBass            // bass level, dB below the loudness reference
	termAir             // treble level, dB below the loudness reference
	termCentroid        // dsp.Features.Centroid
	termKicks           // kicks per second
	termDrums           // snare and hi-hat hits per second
	numTerms
)

// descriptor is the character of a stretch of music, in the terms that
// change between sections.
type descriptor [numTerms]float64

// descriptorUnit is the change in each term that counts as 1 towards the
// novelty: roughly, a change a listener would call a different section.
var descriptorUnit = descriptor{termLoudness: 8, termBass: 10, termAir: 10, termCentroid: 0.1, termKicks: 1.2, termDrums: 5}

const (
	// The character of the music now is its average over sectionShort; it is
	// compared with the average over sectionLong.
	sectionShort = 1200 * time.Millisecond
	sectionLong  = 8 * time.Second
	// After a change the comparison restarts from the new section, once it
	// has had sectionSettle to establish itself.
	sectionSettle = 2500 * time.Millisecond
	// A change waits up to sectionWait for a kick to land on, or for
	// sectionWaitAway while the bass is away: at least bassAwayDB below the
	// level it has had lately (which must be bassPresentDB or more).
	sectionWait     = 800 * time.Millisecond
	sectionWaitAway = 2 * time.Second
	bassAwayDB      = 12.0
	bassPresentDB   = -14.0
	bassFadeDB      = 0.5
	quietDB         = -40.0 // levels are not followed below this
	// quieterBar is how many times further the music must move to count as
	// a new section when it is getting quieter rather than louder.
	quieterBar = 1.5

	// A build-up is the sound getting steadily brighter and busier: the
	// character sampled every buildSample must have risen over each of the
	// last buildSpans stretches of buildSpan, by buildRise (in units of
	// novelty) for full strength. A crescendo that lasts a bar or two, or a
	// new section starting (which the averages take a few seconds to catch
	// up with), doesn't count; a riser or a snare roll that keeps climbing
	// does.
	buildSample  = 250 * time.Millisecond
	buildSpan    = 1500 * time.Millisecond
	buildSpans   = 3
	buildRise    = 0.25
	buildAttack  = time.Second
	buildRelease = 400 * time.Millisecond
)

type sectionResult struct {
	change  bool
	novelty float64
	build   float64
}

// sectionTracker notices when the music changes character.
type sectionTracker struct {
	threshold float64
	gap       time.Duration

	started     bool
	short, long descriptor
	since       time.Duration // since the last change
	settle      time.Duration // time left before the comparison restarts
	pending     bool          // a change waiting for a kick
	waited      time.Duration
	bassSeen    float64 // the bass level the music has had lately, in dB below the loudness reference

	build      float64
	climb      []float64     // how bright and busy the music was, every buildSample, oldest first
	sinceClimb time.Duration // since the last sample
}

func (s *sectionTracker) reset() {
	*s = sectionTracker{threshold: s.threshold, gap: s.gap}
}

// bassShort is the recent bass level in dB below the loudness reference.
func (s *sectionTracker) bassShort() float64 { return s.short[termBass] }

// step takes the frame's descriptor. drop is a drop in this frame (a
// section change of its own, which restarts the comparison); kick is
// whether it holds a kick that is not a drop.
func (s *sectionTracker) step(d descriptor, audible, settling, drop, kick bool, dt time.Duration) sectionResult {
	for _, level := range [...]int{termLoudness, termBass, termAir} {
		d[level] = max(d[level], quietDB)
	}
	if !s.started {
		s.short, s.long, s.started = d, d, true
		s.bassSeen = quietDB
	}
	s.since += dt
	if !audible {
		// Silence is not a section; hold everything until the music returns.
		s.build *= dsp.Decay(dt, buildRelease)
		return sectionResult{build: s.build}
	}
	s.short = blend(s.short, d, dsp.EMAAlpha(dt, sectionShort))
	switch {
	case settling || s.settle > 0:
		s.settle -= dt
		s.long = s.short
	default:
		s.long = blend(s.long, s.short, dsp.EMAAlpha(dt, sectionLong))
	}

	var diff descriptor
	squares := 0.0
	for i := range diff {
		diff[i] = (s.short[i] - s.long[i]) / descriptorUnit[i]
		squares += diff[i] * diff[i]
	}
	res := sectionResult{novelty: math.Sqrt(squares)}
	if diff[termLoudness]+diff[termBass]+diff[termAir] < 0 {
		// Music thinning out counts for less: a phrase trailing off, or the
		// bass pausing for a beat, is not a new section, while a breakdown
		// still clears the bar.
		res.novelty /= quieterBar
	}

	// The bass this music has had lately, fading by bassFadeDB a second.
	s.bassSeen = max(s.short[termBass], s.bassSeen-bassFadeDB*dt.Seconds())

	res.build = s.buildUp(dt)
	if drop {
		// The drop releases the build-up.
		s.build, res.build, s.climb = 0, 0, s.climb[:0]
	}

	switch {
	case drop:
		s.changed()
	case s.pending:
		s.waited += dt
		wait, onKick := sectionWait, kick
		if s.short[termBass] < s.bassSeen-bassAwayDB && s.bassSeen > bassPresentDB {
			// The bass has just gone: a drop may be about to bring it back,
			// and will take the change. Give it time.
			wait, onKick = sectionWaitAway, false
		}
		if onKick || s.waited >= wait {
			res.change = true
			s.changed()
		}
	case res.novelty >= s.threshold && s.since >= s.gap:
		// Wait for a kick, so the change lands on the beat, and so a drop
		// right after the quiet before it takes the change instead.
		s.pending, s.waited = true, 0
	}
	return res
}

// buildUp advances the build-up detector by one frame of music.
func (s *sectionTracker) buildUp(dt time.Duration) float64 {
	span := int(buildSpan / buildSample)
	s.sinceClimb += dt
	if s.sinceClimb >= buildSample {
		s.sinceClimb = 0
		now, unit := s.short, descriptorUnit
		s.climb = append(s.climb, now[termAir]/unit[termAir]+now[termCentroid]/unit[termCentroid]+
			(now[termKicks]+now[termDrums])/unit[termDrums]+now[termLoudness]/unit[termLoudness])
		if len(s.climb) > buildSpans*span+1 {
			s.climb = s.climb[1:]
		}
	}
	target := 0.0
	if len(s.climb) == buildSpans*span+1 {
		rise := math.Inf(1)
		for i := range buildSpans {
			rise = min(rise, s.climb[(i+1)*span]-s.climb[i*span])
		}
		target = utils.Clamp(rise/buildRise, 0.0, 1.0)
	}
	tau := buildRelease
	if target > s.build {
		tau = buildAttack
	}
	s.build += dsp.EMAAlpha(dt, tau) * (target - s.build)
	return s.build
}

// changed starts a new section.
func (s *sectionTracker) changed() {
	s.pending, s.since, s.settle = false, 0, sectionSettle
}

// blend moves a towards b by alpha.
func blend(a, b descriptor, alpha float64) descriptor {
	for i := range a {
		a[i] += alpha * (b[i] - a[i])
	}
	return a
}
