package dsp

import (
	"math"
	"time"
)

// EMAAlpha returns the smoothing factor for an exponential moving average with
// time constant tau, sampled every dt: value += EMAAlpha(dt, tau) * (target - value).
// Using real time constants keeps behaviour independent of the frame rate.
// tau <= 0 means no smoothing.
func EMAAlpha(dt, tau time.Duration) float64 {
	if tau <= 0 {
		return 1
	}
	return 1 - math.Exp(-dt.Seconds()/tau.Seconds())
}

// Decay is the factor by which a value with time constant tau shrinks over dt.
func Decay(dt, tau time.Duration) float64 {
	return 1 - EMAAlpha(dt, tau)
}

// Rate tracks how often something happens, in events per second, averaged
// over about Window.
type Rate struct {
	Window time.Duration
	value  float64
}

// Step advances the rate by dt, counting an event if there was one, and
// returns it.
func (r *Rate) Step(event bool, dt time.Duration) float64 {
	r.value *= Decay(dt, r.Window)
	if event {
		r.value += 1 / r.Window.Seconds()
	}
	return r.value
}
