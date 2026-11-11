package patterns

import (
	"math"
	"math/cmplx"
	"slices"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/utils"
)

const (
	// The chord is the pitch content of the last chordTime; the tonal
	// centre it is compared with is that of the last centreTime.
	chordTime  = 1200 * time.Millisecond
	centreTime = 25 * time.Second
	// harmonyFullTurn is the angle between chord and centre on the circle
	// of fifths that reads as fully away: 60 degrees is two fifths (C to D).
	harmonyFullTurn = math.Pi / 3
	// A chord or centre is clear when the pitch classes agree on a place on
	// the circle; noise and drums spread evenly around it.
	chordClear  = 0.12
	centreClear = 0.06
)

// fifths[k] is the place of pitch class k on the circle of fifths, as a unit
// vector: C, G, D, A ... are each 30 degrees apart, so the notes of a chord,
// and chords that share notes, sit close together.
var fifths = func() (v [12]complex128) {
	for k := range v {
		v[k] = cmplx.Rect(1, 2*math.Pi*float64(k*7%12)/12)
	}
	return v
}()

// tonalTracker follows the harmony: where the sounding notes sit on the
// circle of fifths now (the chord) and on average (the tonal centre).
type tonalTracker struct {
	chord, centre complex128
	started       bool
	value         float64
}

// step returns the harmony (see Output.Harmony) for one frame.
func (t *tonalTracker) step(f dsp.Features, audible, settling bool, dt time.Duration) float64 {
	if !audible {
		return t.value
	}
	var now complex128
	for k, c := range f.Chroma {
		now += complex(c, 0) * fifths[k]
	}
	if !t.started {
		t.chord, t.centre, t.started = now, now, true
	}
	t.chord += complex(dsp.EMAAlpha(dt, chordTime), 0) * (now - t.chord)
	centreTau := centreTime
	if settling {
		// The centre settles on the new music first.
		centreTau = chordTime
	}
	t.centre += complex(dsp.EMAAlpha(dt, centreTau), 0) * (now - t.centre)

	clear := smoothstep(cmplx.Abs(t.chord)/chordClear) * smoothstep(cmplx.Abs(t.centre)/centreClear)
	turn := cmplx.Phase(t.chord * cmplx.Conj(t.centre)) // signed angle from centre to chord
	t.value = clear * utils.Clamp(turn/harmonyFullTurn, -1.0, 1.0)
	return t.value
}

// smoothstep eases x from 0 (at 0.5 or below) to 1 (at 1 or above).
func smoothstep(x float64) float64 {
	x = utils.Clamp(2*x-1, 0.0, 1.0)
	return x * x * (3 - 2*x)
}

const (
	// A frame has a voice when its pitch salience is above voiceSalience:
	// dense mixes and drums stay below it, a singer or a lead line clears it.
	voiceSalience = 0.2

	melodyMedian    = 5 // frames; a lone wrong pitch (an octave slip) is ignored
	melodySmoothing = 120 * time.Millisecond
	melodyAverage   = 8 * time.Second
	melodyFade      = 1200 * time.Millisecond // how quickly the value returns to 0 without a voice
	voiceFade       = 250 * time.Millisecond
	// melodyRange is how many semitones above or below its average the
	// melody reads as fully high or low.
	melodyRange = 7.0
)

// melodyTracker follows the pitch of the most prominent voice (a singer, a
// lead instrument) relative to where it has recently been.
type melodyTracker struct {
	recent  []float64
	pitch   float64 // smoothed, as a MIDI note
	average float64
	voiced  float64 // 0..1: how sure there is a voice
	value   float64
}

// step returns the melody (see Output.Melody) for one frame.
func (m *melodyTracker) step(f dsp.Features, audible bool, dt time.Duration) float64 {
	voice := audible && f.Pitch > 0 && f.PitchSalience > voiceSalience
	if !voice {
		m.voiced *= dsp.Decay(dt, voiceFade)
		m.value *= dsp.Decay(dt, melodyFade)
		return m.value
	}
	m.voiced += dsp.EMAAlpha(dt, voiceFade) * (1 - m.voiced)

	m.recent = append(m.recent, f.Pitch)
	if len(m.recent) > melodyMedian {
		m.recent = m.recent[1:]
	}
	sorted := slices.Clone(m.recent)
	slices.Sort(sorted)
	pitch := sorted[len(sorted)/2]
	if m.pitch == 0 {
		m.pitch, m.average = pitch, pitch
	}
	m.pitch += dsp.EMAAlpha(dt, melodySmoothing) * (pitch - m.pitch)
	m.average += dsp.EMAAlpha(dt, melodyAverage) * (m.pitch - m.average)

	target := utils.Clamp((m.pitch-m.average)/melodyRange, -1.0, 1.0) * m.voiced
	m.value += dsp.EMAAlpha(dt, melodySmoothing) * (target - m.value)
	return m.value
}
