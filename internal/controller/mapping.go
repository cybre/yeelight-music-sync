package controller

import (
	"math"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// The mapping turns what the music is doing (patterns.Output) into one
// colour for the whole light. Each part of the music has its own, separate
// effect, so every reaction can be told apart:
//
//   - loudness sets the base brightness, smoothly: intense sections sit
//     brighter than calm ones
//   - kicks flash the brightness, and nothing else does, so the beat is
//     plain to see. The flash is deeper the harder the kick and the more
//     intense the section: a soft verse pulses gently, a drop pounds. Kicks
//     that fall between the beats (syncopation, bass notes) flash at half
//     strength
//   - held bass notes keep a little of that brightness up for as long as
//     they last
//   - each kick on the beat also steps the hue between the home colour and
//     a neighbouring shade, which holds until the next beat: a second cue
//     for the beat, in intense sections only (Options.BeatColour)
//   - snares, claps and plucked notes nudge the hue towards a neighbouring
//     colour and back (when the beat does not step it)
//   - hi-hats and cymbals wash the colour slightly towards white
//   - each section has a home colour, picked by how intense it is: calm
//     sections get cool colours, intense ones warm. It changes when the music
//     changes character, on a drop (at once, with a white-hot flash), and by
//     a small step at each phrase of a long section
//   - around the home colour, the hue follows the harmony (each chord has
//     its place) and sways with the melody (higher notes one way, lower the
//     other)
//   - a build-up bleaches the colour and raises the brightness until the
//     drop releases it
//
// Nothing moves on a timer. All time constants are in real time (via the
// frame duration), so behaviour does not depend on sample rate or frame size.
const (
	minBrightness = 5.0
	// The base brightness at full loudness: from calmCeiling in the calmest
	// sections to intenseCeiling in the most intense. The rest of the range
	// is headroom for flashes.
	calmCeiling    = 28.0
	intenseCeiling = 46.0
	// baseCurve bends loudness into brightness: above 1, quiet passages
	// are dimmer than a straight line would make them.
	baseCurve = 1.4
	// envelopeShare is how much of the base follows the sound's envelope
	// (note by note) rather than its average loudness. Kept small: anything
	// that moves the brightness between kicks makes the beat harder to see.
	envelopeShare = 0.15

	// Kicks → flash.
	flashMin      = 0.1  // flash level of the weakest kick
	flashCurve    = 2.0  // above 1, weak kicks flash much less than strong ones
	offBeatFlash  = 0.5  // strength left to a kick that falls between the beats...
	offBeatHard   = 0.6  // ...rising back to all of it for kicks from this strength to full
	flashHeadroom = 0.92 // share of the headroom above the base a full flash uses
	calmFlash     = 0.3  // share of the flash depth left in the calmest sections
	flashRising   = 0.01 // a flash growing by more than this per frame is still rising

	// Held bass → brightness held at swellShare of a full flash.
	swellShare   = 0.2
	swellAttack  = 40 * time.Millisecond
	swellRelease = 180 * time.Millisecond

	// Snares → a turn of the hue.
	popTurn = 18.0 // degrees at full strength

	// Kicks on the beat → a step of the hue that holds until the next one,
	// to and from beatTurn degrees off home. The step shrinks to nothing as
	// the section's energy falls from beatFullEnergy to beatNoEnergy, and
	// the hue goes home when no kick has come for beatRest.
	beatTurn       = 22.0
	beatFullEnergy = 0.7
	beatNoEnergy   = 0.3
	beatRest       = 1500 * time.Millisecond

	// Hi-hats → sparkle.
	baseSaturation = 97.0
	sparkleWhite   = 12.0 // saturation lost at full sparkle

	// Hits that come thick and fast each count for less, so sixteenth-note
	// hi-hats shimmer instead of strobing: a hit's effect is divided by
	// 1 + (hits per second)/habituation.
	habituation = 2.5
	rateWindow  = 1500 * time.Millisecond

	// Harmony and melody → hue offset from the home colour.
	harmonyTurn = 45.0 // degrees at the far end of the harmony's range
	melodyTurn  = 25.0 // degrees at the top or bottom of the melody's range

	// Build-up → bleaching and rising brightness.
	buildWhite = 35.0 // saturation lost at the height of a build-up
	buildLift  = 0.3  // share of the headroom the base rises by

	// Drop → white-hot flash that settles into the new colour.
	dropWhite     = 60.0
	dropWhiteFade = 220 * time.Millisecond

	// A phrase start only steps the colour if it has not changed for this long.
	phraseHold = 5 * time.Second

	// DefaultSoftness is the softness used when none is configured: flashes
	// that jump in at once and fade quickly read best as the beat.
	DefaultSoftness = 0.0
	// DefaultPunch and DefaultColour are the Options.Punch and Options.Colour
	// used when none are configured.
	DefaultPunch  = 1.0
	DefaultColour = 1.0
	// DefaultGlide is the Options.Glide used when none is configured:
	// colours move quickly, without quite cutting.
	DefaultGlide = 0.1
	// DefaultBeatColour is the Options.BeatColour used when none is configured.
	DefaultBeatColour = 1.0
)

// feel holds the rise and fade times that decide how abrupt the light looks.
// The bulb applies every change instantly, so all smoothing happens here.
// Brightness and colour are timed separately: flashes can snap while colours
// glide, or the other way round.
type feel struct {
	// Brightness, set by Options.Softness.
	flashAttack  time.Duration // rise time of a kick's flash, and of the base brightness
	flashDecay   time.Duration
	popDecay     time.Duration // fade of a snare's turn of hue
	sparkleDecay time.Duration

	// Colour, set by Options.Glide.
	hueSmoothing time.Duration // how quickly the colour follows harmony and melody
	sectionCut   time.Duration // how quickly a new section's colour takes over
	beatCut      time.Duration // how quickly the beat's step of hue lands
}

// feelFor maps softness 0 (sharp: flashes jump instantly and blink out) to
// 1 (soft: flashes swell in and fade slowly), and glide 0 (colours cut from
// one to the next) to 1 (they drift slowly). Values outside 0..1 are clamped.
func feelFor(softness, glide float64) feel {
	lerp := func(t float64, from, to time.Duration) time.Duration {
		return from + time.Duration(utils.Clamp(t, 0.0, 1.0)*float64(to-from))
	}
	return feel{
		flashAttack:  lerp(softness, 0, 60*time.Millisecond),
		flashDecay:   lerp(softness, 140*time.Millisecond, 420*time.Millisecond),
		popDecay:     lerp(softness, 100*time.Millisecond, 300*time.Millisecond),
		sparkleDecay: lerp(softness, 80*time.Millisecond, 280*time.Millisecond),
		hueSmoothing: lerp(glide, 80*time.Millisecond, 900*time.Millisecond),
		sectionCut:   lerp(glide, 0, 500*time.Millisecond),
		// Kept short even at its slowest: a step that is still on its way
		// when the next beat comes no longer marks the beat.
		beatCut: lerp(glide, 0, 160*time.Millisecond),
	}
}

// swatch is a home colour: a hue that renders cleanly on RGB LEDs, and how
// warm it reads, from 0 (cool: blues) to 1 (warm: reds and oranges).
type swatch struct {
	hue    float64
	warmth float64
}

// palette lists the home colours. Yellow and yellow-green (gapLow to
// gapHigh) are left out: on LED strips they look washed out next to the rest.
var palette = [...]swatch{
	{0, 1.0},    // red
	{18, 0.95},  // vermilion
	{34, 0.9},   // orange
	{48, 0.8},   // amber
	{125, 0.45}, // green
	{155, 0.3},  // spring green
	{180, 0.2},  // cyan
	{205, 0.1},  // azure
	{232, 0.05}, // blue
	{258, 0.2},  // indigo
	{280, 0.4},  // violet
	{302, 0.6},  // magenta
	{325, 0.75}, // pink
	{345, 0.9},  // rose
}

const (
	gapLow  = 58.0
	gapHigh = 112.0

	// Choosing a home colour: its warmth should be within warmthSlack of
	// the section's energy; beyond that, each unit of distance costs
	// warmthWeight. Among the colours that suit, the one furthest from the
	// current colour (up to farEnough degrees) wins, and a colour used
	// among the last len(lightMapper.recent) loses recentPenalty.
	warmthSlack   = 0.15
	warmthWeight  = 4.0
	farEnough     = 120.0
	recentPenalty = 0.5

	sectionMinTurn = 40.0 // a new section's colour is at least this far from the old
	dropMinTurn    = 50.0 // and a drop's this far
	phraseMinTurn  = 20.0 // a phrase's step is between these
	phraseMaxTurn  = 70.0

	// When the section's energy has drifted this far from the warmth of the
	// home colour for mismatchTime (a section that built up or wound down
	// without a clear break), the colour is chosen again on the next kick.
	mismatch     = 0.35
	mismatchTime = 3 * time.Second
	mismatchWait = 800 * time.Millisecond // how long it waits for that kick
)

// LightState is one frame of mapped output plus the intermediate signals,
// which the visualizer, debug log and workbench show.
type LightState struct {
	Hue        float64 // 0..360
	Saturation float64 // 0..100
	Brightness float64 // 0..100

	Home   float64 // the section's home hue
	Change bool    // the home colour changed this frame
	Base   float64 // brightness before flashes, 0..100
	Flash  float64 // kick flash, 0..1
	Pop    float64 // snare, 0..1
	// Sparkle is the hi-hat wash, 0..1.
	Sparkle float64
	// Accent marks frames that must reach the light on time: a kick, the
	// frames of a flash still rising, a change of colour.
	Accent bool
}

type lightMapper struct {
	feel   feel
	punch  float64
	colour float64

	started bool
	level   float64 // what the base brightness follows, smoothed over flashAttack

	flashTarget float64 // envelope set by kicks; flash rises toward it
	flash       float64
	lastKick    float64 // strength of the latest kick
	swell       float64
	pop         float64
	popSign     float64 // which way snares and beats turn the hue: +1 or -1
	beatColour  float64
	stepped     bool          // the last beat stepped the hue away from home
	sinceKick   time.Duration // since the last kick on the beat
	beatStep    float64       // the beat's turn of hue now, in degrees, gliding to its target
	sparkle     float64
	white       float64 // the white-hot part of a drop's flash, 0..1

	snares, hats dsp.Rate

	home        int     // index into palette
	recent      [2]int  // the homes before it, newest first
	homeHue     float64 // where the light's home is now, moving to palette[home]
	cut         bool    // the home is moving quickly, to a new section's colour
	offset      float64 // smoothed hue offset from harmony and melody
	sinceChange time.Duration
	driftFor    time.Duration // how long the energy has not suited the home colour
}

func newLightMapper(opts Options) lightMapper {
	m := lightMapper{
		feel:       feelFor(opts.Softness, opts.Glide),
		punch:      utils.Clamp(opts.Punch, 0.0, 1.5),
		colour:     utils.Clamp(opts.Colour, 0.0, 2.0),
		beatColour: utils.Clamp(opts.BeatColour, 0.0, 2.0),
		popSign:    1,
		snares:     dsp.Rate{Window: rateWindow},
		hats:       dsp.Rate{Window: rateWindow},
		home:       8, // blue: where a quiet start would land anyway
		recent:     [2]int{-1, -1},
	}
	m.homeHue = palette[m.home].hue
	return m
}

// envelope advances a value that rises toward target over attack and, once
// target falls below it, follows target down (target carries the decay).
func envelope(value, target float64, attack, dt time.Duration) float64 {
	if target > value {
		return value + dsp.EMAAlpha(dt, attack)*(target-value)
	}
	return target
}

func (m *lightMapper) step(f dsp.Features, music patterns.Output) LightState {
	dt := f.FrameDuration
	m.sinceChange += dt

	// Home colour.
	changed := false
	switch {
	case music.Drop > 0:
		changed = m.choose(music.Energy, dropMinTurn, 180)
		m.homeHue, m.cut = palette[m.home].hue, false // at once
		m.white = max(m.white, music.Drop*music.Energy)
	case music.Section:
		changed = m.choose(music.Energy, sectionMinTurn, 180)
		m.cut = true
	case music.NewMusic:
		// Music after a long silence starts on a colour of its own.
		changed = m.choose(music.Energy, sectionMinTurn, 180)
		m.homeHue = palette[m.home].hue
	case music.PhraseStart && (music.Audible || music.Beat) && m.sinceChange >= phraseHold:
		// The beat clock keeps counting for a couple of bars after the kicks
		// stop, so phrase starts in silence are ignored.
		changed = m.choose(music.Energy, phraseMinTurn, phraseMaxTurn)
	case m.drifted(music, dt):
		changed = m.choose(music.Energy, sectionMinTurn, 180)
		m.cut = true
	}
	if changed {
		m.sinceChange, m.driftFor = 0, 0
		m.popSign = -m.popSign
		m.stepped = false // a new colour starts at home
	}
	target := palette[m.home].hue
	glide := m.feel.hueSmoothing
	if m.cut {
		glide = m.feel.sectionCut
	}
	m.homeHue = smoothHue(m.homeHue, target, dsp.EMAAlpha(dt, glide))
	if math.Abs(hueDelta(m.homeHue, target)) < 1 {
		m.cut = false
	}

	// Kicks on the beat step the hue away from home and back.
	m.sinceKick += dt
	if music.Beat && !music.OffBeat && !changed {
		m.stepped, m.sinceKick = !m.stepped, 0
	}
	if m.sinceKick >= beatRest {
		m.stepped = false
	}
	stepTo := 0.0
	if m.stepped {
		lively := utils.Clamp((music.Energy-beatNoEnergy)/(beatFullEnergy-beatNoEnergy), 0.0, 1.0)
		stepTo = m.beatColour * beatTurn * lively
	}
	m.beatStep += dsp.EMAAlpha(dt, m.feel.beatCut) * (stepTo - m.beatStep)

	// Harmony and melody move the hue around home.
	m.offset += dsp.EMAAlpha(dt, m.feel.hueSmoothing) * (m.colour*(harmonyTurn*music.Harmony+melodyTurn*music.Melody) - m.offset)

	// Base brightness: the loudness, and the envelope of the sound within it.
	level := (1-envelopeShare)*music.Loudness + envelopeShare*music.Level
	if !m.started {
		m.level, m.started = level, true
	}
	m.level = envelope(m.level, level, m.feel.flashAttack, dt)
	ceiling := calmCeiling + (intenseCeiling-calmCeiling)*music.Energy
	base := minBrightness + (ceiling-minBrightness)*math.Pow(m.level, baseCurve)
	base += buildLift * music.Build * (100 - base)
	headroom := 100 - base

	// Kicks and held bass.
	depth := m.punch * (calmFlash + (1-calmFlash)*music.Energy*music.Energy)
	m.flashTarget *= dsp.Decay(dt, m.feel.flashDecay)
	if music.Kick > 0 {
		kick := music.Kick
		if music.OffBeat {
			// Halved, unless it hits as hard as the beat itself: a
			// syncopated kick or 808, rather than a passing bass note.
			hard := utils.Clamp((music.Kick-offBeatHard)/(1-offBeatHard), 0.0, 1.0)
			kick *= offBeatFlash + (1-offBeatFlash)*hard
		}
		m.flashTarget = max(m.flashTarget, flashMin+(1-flashMin)*math.Pow(kick, flashCurve))
		m.lastKick = music.Kick
	}
	if music.Drop > 0 {
		// A drop flashes deeper than the section it starts would by itself,
		// the more so the longer the bass was away and the harder it hits.
		hit := (1 + m.lastKick) / 2
		m.flashTarget = max(m.flashTarget, flashMin+(1-flashMin)*hit)
		depth = max(depth, m.punch*music.Drop*hit)
	}
	prevFlash := m.flash
	m.flash = envelope(m.flash, m.flashTarget, m.feel.flashAttack, dt)
	swellTau := swellRelease
	if music.Bass > m.swell {
		swellTau = swellAttack
	}
	m.swell += dsp.EMAAlpha(dt, swellTau) * (music.Bass - m.swell)
	if !music.Audible {
		m.swell = 0
	}

	// Snares and hi-hats.
	snareRate := m.snares.Step(music.Snare > 0, dt)
	hatRate := m.hats.Step(music.Hat > 0, dt)
	m.pop *= dsp.Decay(dt, m.feel.popDecay)
	snare := music.Snare / (1 + snareRate/habituation)
	m.pop = max(m.pop, snare)
	m.sparkle *= dsp.Decay(dt, m.feel.sparkleDecay)
	m.sparkle = max(m.sparkle, music.Hat/(1+hatRate/habituation))
	m.white *= dsp.Decay(dt, dropWhiteFade)

	// The snare's nudge gives way to the beat's step, which would bury it.
	nudge := m.colour * popTurn * m.pop * (1 - min(m.beatColour, 1))
	brightness := base + headroom*flashHeadroom*depth*max(m.flash, swellShare*m.swell)
	saturation := baseSaturation - sparkleWhite*m.sparkle - buildWhite*music.Build - dropWhite*m.white

	return LightState{
		Hue:        wrapHue(m.homeHue + clearOfGap(m.homeHue, m.offset+m.popSign*(m.beatStep+nudge))),
		Saturation: utils.Clamp(saturation, 0.0, 100.0),
		Brightness: utils.Clamp(brightness, minBrightness, 100.0),
		Home:       target,
		Change:     changed,
		Base:       base,
		Flash:      m.flash,
		Pop:        m.pop,
		Sparkle:    m.sparkle,
		Accent:     music.Beat || music.Drop > 0 || changed || m.flash > prevFlash+flashRising,
	}
}

// drifted reports whether the colour should be chosen again because the
// section's energy no longer suits it (see mismatch).
func (m *lightMapper) drifted(music patterns.Output, dt time.Duration) bool {
	if !music.Audible || math.Abs(palette[m.home].warmth-music.Energy) < mismatch {
		m.driftFor = 0
		return false
	}
	m.driftFor += dt
	switch {
	case m.driftFor < mismatchTime || m.sinceChange < phraseHold:
		return false
	case music.Beat || m.driftFor >= mismatchTime+mismatchWait:
		m.driftFor = 0
		return true
	}
	return false
}

// choose moves home to the palette colour that best suits a section of the
// given energy, among those between minTurn and maxTurn degrees from the
// current one. It reports whether home changed.
func (m *lightMapper) choose(energy, minTurn, maxTurn float64) bool {
	best, bestScore := -1, math.Inf(-1)
	for i, s := range palette {
		turn := math.Abs(hueDelta(palette[m.home].hue, s.hue))
		if i == m.home || turn < minTurn || turn > maxTurn {
			continue
		}
		score := -warmthWeight*max(math.Abs(s.warmth-energy)-warmthSlack, 0) + min(turn, farEnough)/farEnough
		for _, r := range m.recent {
			if r == i {
				score -= recentPenalty
			}
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return false
	}
	copy(m.recent[1:], m.recent[:])
	m.recent[0] = m.home
	m.home = best
	return true
}

// clearOfGap shortens a turn away from the hue home so that it stops short
// of the yellow-green the palette leaves out (gapLow to gapHigh): the closer
// home is to that gap, the less the hue moves towards it. Turns that stay
// well clear are unchanged.
func clearOfGap(home, turn float64) float64 {
	room := math.Mod(gapLow-home+360, 360) // degrees from home up to the gap
	if turn < 0 {
		room = math.Mod(home-gapHigh+360, 360) // and down to it
	}
	if room < 1 {
		return 0
	}
	return math.Copysign(room*math.Tanh(math.Abs(turn)/room), turn)
}

func wrapHue(h float64) float64 {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	return h
}

// hueDelta is the signed shortest turn from a to b, in -180..180 degrees.
func hueDelta(a, b float64) float64 {
	return math.Mod(b-a+540, 360) - 180
}

// smoothHue moves current toward target by alpha along the shorter way round the wheel.
func smoothHue(current, target, alpha float64) float64 {
	return wrapHue(current + alpha*hueDelta(current, target))
}
