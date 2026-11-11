package patterns

import (
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/utils"
)

const (
	// onsetAverage is the time over which a range's onset strength is
	// averaged; a hit must stand out from that average.
	onsetAverage = time.Second
	// fullHit is the onset strength of a clear hit. The strongest recent hit
	// is graded 1 only if it is at least this strong, so the faint ticks of
	// a quiet passage don't count as full hits.
	fullHit = 0.8
	// takeover is how many times stronger an onset must be than the hit just
	// before it to replace that hit rather than be ignored as part of it.
	takeover = 1.5
)

// onsetDetector finds the hits (drum hits, plucked or struck notes) in one
// range's onset strength (see dsp.Features.Flux) and grades each against the
// strongest recent one.
type onsetDetector struct {
	threshold   float64       // how many times the recent average a hit must exceed
	floor       float64       // and by at least this much
	minGap      time.Duration // hits closer than this to the last one are part of it
	memory      time.Duration // how long the strongest recent hit sets the bar for full strength
	minStrength float64       // weaker hits are ignored

	average float64
	peak    float64       // strongest recent hit, fading over memory
	prev    float64       // the previous frame's onset strength
	since   time.Duration // time since the last hit started
	total   float64       // onset strength the current hit has accumulated
	growing bool          // a hit started in the previous frame
	started bool          // whether since is meaningful
}

// step takes the range's onset strength for one frame. It returns the
// strength (0..1) of a hit sounding in this frame, 0 if there is none, and
// whether the hit started in this frame. An attack can straddle two frames:
// the hit is then reported again in its second frame (started false) with its
// full strength, which is at least the first.
func (d *onsetDetector) step(flux float64, dt time.Duration) (strength float64, started bool) {
	d.since += dt
	d.peak *= dsp.Decay(dt, d.memory)
	bar := d.floor + d.threshold*d.average
	d.average += dsp.EMAAlpha(dt, onsetAverage) * (flux - d.average)
	prev := d.prev
	d.prev = flux

	if d.growing {
		d.growing = false
		if flux > bar/2 {
			d.total += flux
			return d.grade(d.total), false
		}
	}
	if flux <= bar {
		return 0, false
	}
	// The frame before may hold the first part of the attack.
	total := flux + prev
	if d.started && d.since < d.minGap {
		// Too soon to be another hit, unless the last one was only the
		// lead-in to this much stronger one (a grace note before a kick),
		// which then takes its place.
		if total < takeover*d.total {
			return 0, false
		}
		d.total, d.growing = total, true
		return d.grade(total), false
	}
	if s := utils.Clamp(total/max(d.peak, total, fullHit), 0.0, 1.0); s < d.minStrength {
		return 0, false
	}
	d.total, d.growing, d.since, d.started = total, true, 0, true
	return d.grade(total), true
}

// grade rates a hit against the strongest recent one, which it may become.
func (d *onsetDetector) grade(total float64) float64 {
	d.peak = max(d.peak, total)
	return utils.Clamp(total/max(d.peak, fullHit), 0.0, 1.0)
}
