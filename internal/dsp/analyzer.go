// Package dsp turns blocks of audio into per-frame measurements: how loud
// each part of the spectrum is, where it just got louder (onsets), which
// notes are sounding (chroma) and the pitch of the most prominent one.
package dsp

import (
	"math"
	"math/cmplx"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// Range is a part of the spectrum that tends to hold one kind of sound.
type Range int

const (
	Low      Range = iota // 30-150 Hz: kick drums, bass notes
	Body                  // 150-800 Hz: snare and tom bodies, chords, low voice
	Presence              // 800-5000 Hz: snare crack, claps, voice, lead instruments
	Air                   // 5-16 kHz: hi-hats, cymbals, sibilance
	NumRanges
)

// rangeEdges are the boundaries between the Ranges, in Hz.
var rangeEdges = [NumRanges + 1]float64{30, 150, 800, 5000, 16000}

const (
	// The spectrum for levels and onsets covers the last shortWindow of
	// audio; the one for pitch covers longWindow, for finer frequency
	// resolution (about 12 Hz at 48 kHz). Both end at the newest sample.
	shortWindow = 40 * time.Millisecond
	longWindow  = 80 * time.Millisecond

	// bandsPerOctave is the resolution of the bands onsets are measured in.
	bandsPerOctave = 3

	// Onsets compare log-compressed band levels: log(1 + fluxCompression *
	// level / reference). The reference follows the loudest band (falling
	// back over referenceDecay), so onset strengths don't depend on the input
	// gain. Levels more than about 40 dB below it count for little.
	fluxCompression = 100.0
	referenceDecay  = 8 * time.Second
	referenceFloor  = 1e-4 // -80 dBFS: quieter input is treated as noise

	// Pitch is read from spectral peaks between these frequencies.
	chromaLowHz  = 100.0
	chromaHighHz = 4000.0
	// peakFloor is how far below the strongest peak a peak may be and still count.
	peakFloor = 0.03

	// The melody is the pitch whose harmonics carry the most energy, searched
	// from melodyLowNote to melodyHighNote (MIDI notes: C3 to C6) in steps of
	// 1/melodySteps of a semitone.
	melodyLowNote   = 48.0
	melodyHighNote  = 84.0
	melodySteps     = 3
	melodyHarmonics = 5
	harmonicDecay   = 0.8 // weight of each harmonic relative to the one below
	// A pitch near the previous frame's gets up to this much extra weight,
	// so the track doesn't hop between notes of similar strength.
	melodyContinuity = 0.25
	melodyReach      = 2.0 // semitones over which that bonus fades
)

// Features are the measurements of one frame of audio.
type Features struct {
	Timestamp     time.Time
	FrameDuration time.Duration

	// Level is the magnitude of each Range over the last shortWindow; a
	// full-scale sine reads about 1.
	Level [NumRanges]float64
	// Flux is each Range's onset strength: how much its bands rose since the
	// previous frame, on a log scale, averaged over the bands. It is
	// independent of the input gain.
	Flux [NumRanges]float64
	// Centroid is the spectrum's centre of mass on a log scale: 0 at 100 Hz,
	// 0.5 at 1 kHz, 1 at 10 kHz (see LogFrequencyNorm).
	Centroid float64

	// Chroma is how strongly each of the 12 pitch classes (C, C#, ... B)
	// sounds, summing to 1; all zero when nothing pitched is heard.
	Chroma [12]float64
	// Pitch is the most prominent pitch as a MIDI note number (60 = middle
	// C), 0 if there is none; PitchSalience (0..1) is how much of the pitched
	// sound its harmonics account for.
	Pitch         float64
	PitchSalience float64
}

// band is a run of FFT bins [lo, hi) whose energy is summed.
type band struct {
	lo, hi int
	rng    Range
}

// Analyzer measures frames of mono audio. It keeps a short history of
// samples, so frames must be passed in order. Not safe for concurrent use.
type Analyzer struct {
	sampleRate float64
	frameSize  int

	history []float64 // the newest len(longWin) samples

	shortWin, longWin []float64
	shortBuf, longBuf []float64
	shortFFT, longFFT *fftPlan
	shortMag, longMag []float64
	shortHz, longHz   float64 // bin widths

	bands      []band
	rangeBands [NumRanges]int // number of bands in each range
	comp, prev []float64      // compressed band levels: this frame, previous frame
	reference  float64

	melodyNotes []float64 // candidate pitches, MIDI
	melodyHz    []float64 // their frequencies
	lastPitch   float64
}

// NewAnalyzer returns an Analyzer for frames of frameSize samples.
func NewAnalyzer(sampleRate float64, frameSize int) *Analyzer {
	if frameSize <= 0 {
		panic("dsp: frameSize must be > 0")
	}
	if sampleRate <= 0 {
		panic("dsp: sampleRate must be > 0")
	}
	// Each window spans at least two frames, so every sample is seen near
	// the middle of one window, where the Hann window doesn't attenuate it.
	shortN := max(pow2Ceil(shortWindow.Seconds()*sampleRate), 2*frameSize)
	longN := max(pow2Ceil(longWindow.Seconds()*sampleRate), shortN)

	a := &Analyzer{
		sampleRate: sampleRate,
		frameSize:  frameSize,
		history:    make([]float64, longN),
		shortWin:   HannWindow(shortN),
		longWin:    HannWindow(longN),
		shortBuf:   make([]float64, shortN),
		longBuf:    make([]float64, longN),
		shortFFT:   newFFTPlan(shortN),
		longFFT:    newFFTPlan(longN),
		shortMag:   make([]float64, shortN/2+1),
		longMag:    make([]float64, longN/2+1),
		shortHz:    sampleRate / float64(shortN),
		longHz:     sampleRate / float64(longN),
		reference:  referenceFloor,
	}
	a.bands = makeBands(a.shortHz, len(a.shortMag))
	for _, b := range a.bands {
		a.rangeBands[b.rng]++
	}
	a.comp = make([]float64, len(a.bands))
	a.prev = make([]float64, len(a.bands))
	for n := melodyLowNote; n <= melodyHighNote; n += 1.0 / melodySteps {
		a.melodyNotes = append(a.melodyNotes, n)
		a.melodyHz = append(a.melodyHz, hzOf(n))
	}
	return a
}

// makeBands splits the bins from rangeEdges[0] to the last edge into bands
// bandsPerOctave to the octave, each at least one bin wide and inside one Range.
func makeBands(binHz float64, bins int) []band {
	var bands []band
	lo := int(math.Ceil(rangeEdges[0] / binHz))
	for r := Low; r < NumRanges; r++ {
		end := min(int(math.Ceil(rangeEdges[r+1]/binHz)), bins)
		for lo < end {
			hi := int(math.Ceil(float64(lo) * math.Pow(2, 1.0/bandsPerOctave)))
			hi = utils.Clamp(hi, lo+1, end)
			bands = append(bands, band{lo: lo, hi: hi, rng: r})
			lo = hi
		}
	}
	return bands
}

func pow2Ceil(v float64) int {
	n := 1
	for float64(n) < v {
		n <<= 1
	}
	return n
}

// FrameDuration is how long a frame of frameSize samples lasts.
func FrameDuration(frameSize int, sampleRate float64) time.Duration {
	return time.Duration(float64(frameSize) / sampleRate * float64(time.Second))
}

// Process measures the next frame, which must hold frameSize samples.
func (a *Analyzer) Process(frame []float64, ts time.Time) Features {
	if len(frame) != a.frameSize {
		panic("dsp: frame length mismatch")
	}
	if n := len(a.history); a.frameSize >= n {
		copy(a.history, frame[a.frameSize-n:])
	} else {
		copy(a.history, a.history[a.frameSize:])
		copy(a.history[n-a.frameSize:], frame)
	}
	dt := FrameDuration(a.frameSize, a.sampleRate)

	f := Features{Timestamp: ts, FrameDuration: dt}
	spectrum(a.history[len(a.history)-len(a.shortWin):], a.shortWin, a.shortBuf, a.shortFFT, a.shortMag)
	a.levelsAndOnsets(&f, dt)
	spectrum(a.history, a.longWin, a.longBuf, a.longFFT, a.longMag)
	a.pitch(&f)
	return f
}

// spectrum writes the magnitude spectrum of samples (windowed) to mag, scaled
// so a full-scale sine peaks at 1.
func spectrum(samples, window, buf []float64, plan *fftPlan, mag []float64) {
	for i, s := range samples {
		buf[i] = s * window[i]
	}
	scale := 4 / float64(len(samples)) // Hann window: coherent gain 1/2, one-sided spectrum
	for i, c := range plan.run(buf)[:len(mag)] {
		mag[i] = cmplx.Abs(c) * scale
	}
}

func (a *Analyzer) levelsAndOnsets(f *Features, dt time.Duration) {
	var (
		energy   [NumRanges]float64
		loudest  float64
		weighted float64 // for the centroid
		total    float64
	)
	levels := a.comp // reused: holds raw band levels until compressed below
	for i, b := range a.bands {
		sum := 0.0
		for bin := b.lo; bin < b.hi; bin++ {
			m := a.shortMag[bin]
			sum += m * m
			weighted += float64(bin) * a.shortHz * m
			total += m
		}
		energy[b.rng] += sum
		levels[i] = math.Sqrt(sum)
		loudest = max(loudest, levels[i])
	}
	for r := range energy {
		f.Level[r] = math.Sqrt(energy[r])
	}
	if total > 1e-9 {
		f.Centroid = LogFrequencyNorm(weighted / total)
	}

	a.reference = max(loudest, a.reference*Decay(dt, referenceDecay), referenceFloor)
	for i := range levels {
		a.comp[i] = math.Log1p(fluxCompression * levels[i] / a.reference)
	}
	for i, b := range a.bands {
		// A band is compared with the loudest of itself and its neighbours a
		// frame ago, so a note gliding into the next band is not an onset.
		was := a.prev[i]
		if i > 0 {
			was = max(was, a.prev[i-1])
		}
		if i+1 < len(a.prev) {
			was = max(was, a.prev[i+1])
		}
		if rise := a.comp[i] - was; rise > 0 {
			f.Flux[b.rng] += rise
		}
	}
	for r := range f.Flux {
		if a.rangeBands[r] > 0 {
			f.Flux[r] /= float64(a.rangeBands[r])
		}
	}
	a.prev, a.comp = a.comp, a.prev
}

// pitch fills in the chroma and the melody pitch.
func (a *Analyzer) pitch(f *Features) {
	lo := max(int(chromaLowHz/a.longHz), 1)
	hi := min(int(chromaHighHz/a.longHz), len(a.longMag)-2)

	strongest, total := 0.0, 0.0
	for i := lo; i <= hi; i++ {
		strongest = max(strongest, a.longMag[i])
		total += a.longMag[i]
	}
	floor := max(strongest*peakFloor, a.reference*1e-3)
	if strongest <= referenceFloor || total <= 0 {
		a.lastPitch = 0
		return
	}

	var chromaSum float64
	for i := lo; i <= hi; i++ {
		m := a.longMag[i]
		if m < floor || m < a.longMag[i-1] || m <= a.longMag[i+1] {
			continue
		}
		// A parabola through the peak and its neighbours gives its frequency
		// to a fraction of a bin.
		l, r := a.longMag[i-1], a.longMag[i+1]
		offset := 0.5 * (l - r) / (l - 2*m + r)
		note := noteOf((float64(i) + offset) * a.longHz)

		// Shared between the two nearest pitch classes. The square root
		// keeps one loud partial from drowning the rest of a chord.
		w := math.Sqrt(m)
		class := math.Mod(note, 12)
		k := int(math.Floor(class))
		frac := class - float64(k)
		f.Chroma[k%12] += w * (1 - frac)
		f.Chroma[(k+1)%12] += w * frac
		chromaSum += w
	}
	if chromaSum > 0 {
		for i := range f.Chroma {
			f.Chroma[i] /= chromaSum
		}
	}
	f.Pitch, f.PitchSalience = a.melody(total)
	a.lastPitch = f.Pitch
}

// melody finds the pitch whose harmonics carry the most magnitude. total is
// the magnitude of the whole pitch range, which the salience is relative to.
func (a *Analyzer) melody(total float64) (note, salience float64) {
	best, bestScore, bestSum := 0.0, 0.0, 0.0
	for k, n := range a.melodyNotes {
		hz := a.melodyHz[k]
		sum, weight := 0.0, 1.0
		for h := 1; h <= melodyHarmonics; h++ {
			bin := float64(h) * hz / a.longHz
			i := int(bin)
			if i+1 >= len(a.longMag) {
				break
			}
			// The level at the harmonic: between the two nearest bins.
			frac := bin - float64(i)
			sum += weight * (a.longMag[i]*(1-frac) + a.longMag[i+1]*frac)
			weight *= harmonicDecay
		}
		score := sum
		if a.lastPitch > 0 {
			d := (n - a.lastPitch) / melodyReach
			score *= 1 + melodyContinuity*math.Exp(-d*d/2)
		}
		if score > bestScore {
			best, bestScore, bestSum = n, score, sum
		}
	}
	if bestSum <= 0 {
		return 0, 0
	}
	// A lone harmonic tone puts roughly a third of its magnitude on the
	// exact harmonic bins (the rest is in each peak's skirts).
	return best, utils.Clamp(3*bestSum/total, 0.0, 1.0)
}

// noteOf converts a frequency to a MIDI note number (A4 = 440 Hz = 69).
func noteOf(hz float64) float64 {
	return 69 + 12*math.Log2(hz/440)
}

func hzOf(note float64) float64 {
	return 440 * math.Pow(2, (note-69)/12)
}

// Bounds of the log-frequency scale used by LogFrequencyNorm. Music's spectral
// centroid lives in this range, so it spreads across 0..1; dividing by
// Nyquist instead squashes typical music into roughly 0.05..0.15.
const (
	logNormLowHz  = 100.0
	logNormHighHz = 10000.0
)

// LogFrequencyNorm maps a frequency onto 0..1 on a log scale between 100 Hz
// (0) and 10 kHz (1), so 1 kHz maps to 0.5.
func LogFrequencyNorm(hz float64) float64 {
	if hz <= logNormLowHz {
		return 0
	}
	return utils.Clamp(math.Log(hz/logNormLowHz)/math.Log(logNormHighHz/logNormLowHz), 0.0, 1.0)
}

// RootMeanSquare computes the RMS value of a frame.
func RootMeanSquare(frame []float64) float64 {
	if len(frame) == 0 {
		return 0
	}
	var sumSquares float64
	for _, sample := range frame {
		sumSquares += sample * sample
	}
	return math.Sqrt(sumSquares / float64(len(frame)))
}

// ToMono averages interleaved multi-channel data into a mono frame.
func ToMono(samples []float32, channels int, dst []float64) []float64 {
	if channels <= 0 {
		channels = 1
	}
	frameLen := len(samples) / channels
	if cap(dst) < frameLen {
		dst = make([]float64, frameLen)
	} else {
		dst = dst[:frameLen]
	}
	if frameLen == 0 {
		return dst
	}
	idx := 0
	for i := range frameLen {
		sum := 0.0
		for c := 0; c < channels; c++ {
			sum += float64(samples[idx])
			idx++
		}
		dst[i] = sum / float64(channels)
	}
	return dst
}

// HannWindow returns a precomputed Hann window for the requested size.
func HannWindow(n int) []float64 {
	if n <= 0 {
		return nil
	}
	window := make([]float64, n)
	if n == 1 {
		window[0] = 1
		return window
	}
	for i := range n {
		window[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n-1))
	}
	return window
}
