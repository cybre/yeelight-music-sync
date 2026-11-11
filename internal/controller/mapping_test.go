package controller

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
)

const frame = 21333 * time.Microsecond // 1024 samples at 48 kHz

var tick = dsp.Features{FrameDuration: frame}

// gentle is a middling softness and glide, for the tests of how a softer
// setting behaves (the defaults are sharp).
const gentle = 0.5

// playing is steady music at full loudness in a section of the given energy.
func playing(energy float64) patterns.Output {
	return patterns.Output{Audible: true, Loudness: 1, Level: 0.8, Energy: energy, BeatInPhrase: -1}
}

// mapperWith returns a mapper whose brightness and colour both move as
// gently as softness says.
func mapperWith(softness float64) *lightMapper {
	opts := DefaultOptions()
	opts.Softness, opts.Glide = softness, softness
	m := newLightMapper(opts)
	return &m
}

// withoutBeatColour is a mapper whose kicks don't step the hue, so that
// snares nudge it.
func withoutBeatColour(softness float64) *lightMapper {
	opts := DefaultOptions()
	opts.Softness, opts.Glide, opts.BeatColour = softness, softness, 0
	m := newLightMapper(opts)
	return &m
}

// run steps the mapper through d of the same music and returns the last state.
func run(m *lightMapper, d time.Duration, music patterns.Output) LightState {
	var s LightState
	for range int(d / frame) {
		s = m.step(tick, music)
	}
	return s
}

// with returns music changed by edit.
func with(music patterns.Output, edit func(*patterns.Output)) patterns.Output {
	edit(&music)
	return music
}

func turnFrom(home, hue float64) float64 { return hueDelta(home, hue) }

func warmthOf(hue float64) float64 {
	for _, s := range palette {
		if s.hue == hue {
			return s.warmth
		}
	}
	return math.NaN()
}

func TestSteadyMusicHoldsItsHomeColour(t *testing.T) {
	m := mapperWith(gentle)
	s := run(m, 10*time.Second, playing(0.5))

	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 0.5)
	assert.InDelta(t, baseSaturation, s.Saturation, 0.5)
	assert.InDelta(t, s.Base, s.Brightness, 0.5, "no flashes: the brightness is the base")
	assert.False(t, s.Change)
	assert.False(t, s.Accent)
}

func TestBaseBrightnessFollowsLoudnessAndEnergy(t *testing.T) {
	base := func(music patterns.Output) float64 {
		return run(mapperWith(gentle), 3*time.Second, music).Brightness
	}
	intense, calm := base(playing(0.9)), base(playing(0.1))
	assert.Greater(t, intense, calm+8, "an intense section sits brighter than a calm one")
	assert.Less(t, intense, 50.0, "leaving headroom for flashes")

	quiet := base(with(playing(0.5), func(o *patterns.Output) { o.Loudness, o.Level = 0.3, 0.3 }))
	assert.Less(t, quiet, base(playing(0.5))-12)
	assert.Greater(t, quiet, minBrightness)

	assert.InDelta(t, minBrightness, base(patterns.Output{BeatInPhrase: -1}), 0.01, "silence")
}

func TestNotesBetweenKicksBarelyMoveTheBrightness(t *testing.T) {
	m := mapperWith(0)
	before := run(m, 3*time.Second, playing(0.5)).Brightness
	struck := m.step(tick, with(playing(0.5), func(o *patterns.Output) { o.Level, o.Snare, o.Hat = 1, 1, 1 }))
	assert.InDelta(t, before, struck.Brightness, 2.5, "only kicks flash, so the beat is plain to see")
}

func TestKicksBetweenTheBeatsFlashLess(t *testing.T) {
	flash := func(strength float64, offBeat bool) float64 {
		m := mapperWith(0)
		base := run(m, 3*time.Second, playing(0.9)).Brightness
		return m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick, o.OffBeat = strength, offBeat })).Brightness - base
	}
	assert.Less(t, flash(0.6, true), 0.5*flash(0.6, false), "a passing bass note between the beats")
	assert.Greater(t, flash(0.6, true), 4.0, "still shows")
	assert.InDelta(t, flash(1, false), flash(1, true), 0.5, "a syncopated kick that hits as hard as the beat flashes like it")
}

func TestKickFlashesAtOnceThenFades(t *testing.T) {
	m := mapperWith(0)
	base := run(m, 3*time.Second, playing(0.9)).Brightness

	hit := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick, o.Beat, o.BeatStrength = 1, true, 1 }))
	assert.Greater(t, hit.Brightness, base+35, "the flash shows on the kick's own frame")
	assert.GreaterOrEqual(t, hit.Brightness, 1.8*base, "and stands well clear of the base")

	after := run(m, 700*time.Millisecond, playing(0.9))
	assert.InDelta(t, base, after.Brightness, 2, "gone 700 ms later")
}

func TestFlashesAreGentlerInCalmSections(t *testing.T) {
	flash := func(energy float64) float64 {
		m := mapperWith(0)
		base := run(m, 3*time.Second, playing(energy)).Brightness
		return m.step(tick, with(playing(energy), func(o *patterns.Output) { o.Kick = 1 })).Brightness - base
	}
	assert.Greater(t, flash(0.9), 2*flash(0.2))
	assert.Greater(t, flash(0.2), 10.0, "but a kick always shows")
}

func TestWeakerKicksFlashLess(t *testing.T) {
	flash := func(strength float64) float64 {
		m := mapperWith(0)
		base := run(m, 3*time.Second, playing(0.9)).Brightness
		return m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick = strength })).Brightness - base
	}
	assert.Greater(t, flash(1), flash(0.3)+10)
}

// flashShape returns brightness above base for each frame after a full-strength kick.
func flashShape(softness float64, frames int) []float64 {
	m := mapperWith(softness)
	base := run(m, 3*time.Second, playing(0.9)).Brightness
	curve := make([]float64, frames)
	for i := range curve {
		music := playing(0.9)
		if i == 0 {
			music.Kick = 1
		}
		curve[i] = m.step(tick, music).Brightness - base
	}
	return curve
}

func TestSofterMeansSlowerRiseAndLongerFade(t *testing.T) {
	sharp, soft := flashShape(0, 30), flashShape(1, 30)

	assert.Greater(t, sharp[0], soft[0], "sharp rises faster")
	assert.Greater(t, soft[20], sharp[20], "soft is still glowing ~430 ms later")

	assert.Equal(t, feelFor(0, 0), feelFor(-1, -1), "softness and glide are clamped")
	assert.Equal(t, feelFor(1, 1), feelFor(2, 2), "softness and glide are clamped")
}

func TestKickGrowingOverTwoFramesTopsUpTheFlash(t *testing.T) {
	m := mapperWith(0)
	run(m, 3*time.Second, playing(0.9))
	first := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick = 0.4 }))
	second := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick = 1 }))
	assert.Greater(t, second.Brightness, first.Brightness+10)
}

func TestHeldBassKeepsTheLightUp(t *testing.T) {
	m := mapperWith(gentle)
	base := run(m, 3*time.Second, playing(0.9)).Brightness

	held := run(m, time.Second, with(playing(0.9), func(o *patterns.Output) { o.Bass = 1 }))
	assert.Greater(t, held.Brightness, base+8, "for as long as the note lasts")
	kick := flashShape(0, 1)[0]
	assert.Less(t, held.Brightness-base, kick/2, "but well short of a kick's flash")

	released := run(m, 800*time.Millisecond, playing(0.9))
	assert.InDelta(t, base, released.Brightness, 1)
}

func TestSnareTurnsTheHueAndComesBack(t *testing.T) {
	m := withoutBeatColour(gentle)
	before := run(m, 3*time.Second, playing(0.9))

	hit := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Snare = 1 }))
	assert.Greater(t, math.Abs(turnFrom(hit.Home, hit.Hue)), 8.0)
	assert.InDelta(t, before.Saturation, hit.Saturation, 0.5, "the hue only")
	assert.InDelta(t, before.Brightness, hit.Brightness, 0.5, "the hue only")
	assert.False(t, hit.Accent, "a snare can wait for the rate cap")

	after := run(m, 1500*time.Millisecond, playing(0.9))
	assert.InDelta(t, 0, turnFrom(after.Home, after.Hue), 1)
}

// settled is a mapper that has been playing a section of the given energy
// for a while, on a home colour that suits it.
func settled(softness, energy float64) *lightMapper {
	m := withoutBeatColour(softness)
	m.step(tick, with(playing(energy), func(o *patterns.Output) { o.Section = true }))
	run(m, 6*time.Second, playing(energy))
	return m
}

func TestHitsThatComeThickAndFastCountForLess(t *testing.T) {
	m := settled(gentle, 0.9)
	hit := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Snare = 1 }))
	single := math.Abs(turnFrom(hit.Home, hit.Hue))

	// Eight a second for three seconds.
	m = settled(gentle, 0.9)
	worst := 0.0
	for i := range int(3 * time.Second / frame) {
		music := playing(0.9)
		if i%6 == 0 {
			music.Snare, music.Hat = 1, 1
		}
		s := m.step(tick, music)
		if i > int(2*time.Second/frame) {
			worst = max(worst, math.Abs(turnFrom(s.Home, s.Hue)))
			assert.Greater(t, s.Saturation, baseSaturation-8, "sixteenth notes shimmer, they don't strobe")
		}
	}
	assert.Less(t, worst, 0.5*single)
}

func TestHiHatWashesTheColourTowardsWhite(t *testing.T) {
	m := mapperWith(gentle)
	before := run(m, 3*time.Second, playing(0.9))

	hit := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Hat = 1 }))
	assert.Less(t, hit.Saturation, before.Saturation-6)
	assert.Greater(t, hit.Saturation, before.Saturation-sparkleWhite-0.5, "a wash, not a white flash")
	assert.InDelta(t, 0, turnFrom(hit.Home, hit.Hue), 0.5, "the hue stays")
	assert.InDelta(t, before.Brightness, hit.Brightness, 0.5, "and so does the brightness")
	assert.False(t, hit.Accent, "a hi-hat can wait for the rate cap")

	after := run(m, 1500*time.Millisecond, playing(0.9))
	assert.InDelta(t, before.Saturation, after.Saturation, 1)
}

func TestHarmonyAndMelodyMoveTheHueAroundHome(t *testing.T) {
	// A calm section: it keeps the blue the mapper starts on, which has room
	// to turn either way.
	offset := func(colour float64, edit func(*patterns.Output)) float64 {
		opts := DefaultOptions()
		opts.Colour = colour
		m := newLightMapper(opts)
		run(&m, 3*time.Second, playing(0.1))
		s := run(&m, 3*time.Second, with(playing(0.1), edit))
		return turnFrom(s.Home, s.Hue)
	}
	up := offset(1, func(o *patterns.Output) { o.Harmony = 1 })
	down := offset(1, func(o *patterns.Output) { o.Harmony = -1 })
	assert.InDelta(t, harmonyTurn, up, 3)
	assert.InDelta(t, -harmonyTurn, down, 3)
	assert.InDelta(t, harmonyTurn/2, offset(1, func(o *patterns.Output) { o.Harmony = 0.5 }), 2)

	assert.InDelta(t, melodyTurn, offset(1, func(o *patterns.Output) { o.Melody = 1 }), 2)
	assert.InDelta(t, -melodyTurn, offset(1, func(o *patterns.Output) { o.Melody = -1 }), 2)

	assert.InDelta(t, 0, offset(0, func(o *patterns.Output) { o.Harmony, o.Melody, o.Snare = 1, 1, 1 }), 0.01, "colour movement off")
}

func TestHueGlidesWithTheHarmony(t *testing.T) {
	m := mapperWith(gentle)
	run(m, 3*time.Second, playing(0.1))
	chord := with(playing(0.1), func(o *patterns.Output) { o.Harmony = 1 })
	first := m.step(tick, chord)
	assert.Less(t, math.Abs(turnFrom(first.Home, first.Hue)), 5.0, "no jump on the chord change")
	assert.False(t, first.Accent)
}

func TestNewSectionGetsAColourThatSuitsItsEnergy(t *testing.T) {
	for _, tc := range []struct {
		energy             float64
		minWarmth, maxWarm float64
	}{
		{0.95, 0.75, 1},
		{0.5, 0.3, 0.7},
		{0.1, 0, 0.3},
	} {
		m := mapperWith(gentle)
		before := run(m, 6*time.Second, playing(tc.energy))
		s := m.step(tick, with(playing(tc.energy), func(o *patterns.Output) { o.Section = true }))

		assert.True(t, s.Change)
		assert.True(t, s.Accent, "a colour change must reach the light on time")
		w := warmthOf(s.Home)
		assert.GreaterOrEqual(t, w, tc.minWarmth, "energy %v got hue %v", tc.energy, s.Home)
		assert.LessOrEqual(t, w, tc.maxWarm, "energy %v got hue %v", tc.energy, s.Home)
		assert.GreaterOrEqual(t, math.Abs(hueDelta(before.Home, s.Home)), sectionMinTurn)

		after := run(m, 2*time.Second, playing(tc.energy))
		assert.InDelta(t, 0, turnFrom(after.Home, after.Hue), 1, "the new colour has taken over within two seconds")
		assert.Equal(t, s.Home, after.Home, "and stays until the music changes")
	}
}

func TestSectionsInARowGetDifferentColours(t *testing.T) {
	m := mapperWith(gentle)
	homes := []float64{run(m, 6*time.Second, playing(0.9)).Home}
	for range 8 {
		s := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Section = true }))
		homes = append(homes, s.Home)
		run(m, 6*time.Second, playing(0.9))
	}
	for i := 2; i < len(homes); i++ {
		assert.NotEqual(t, homes[i-1], homes[i])
		assert.NotEqual(t, homes[i-2], homes[i], "no flipping back and forth between two colours")
	}
	for _, h := range homes[1:] {
		assert.GreaterOrEqual(t, warmthOf(h), 0.6, "intense sections stay in warm colours (got hue %v)", h)
	}
}

func TestDropChangesColourAtOnceWithAWhiteHotFlash(t *testing.T) {
	m := mapperWith(gentle)
	before := run(m, 6*time.Second, playing(0.3)) // the breakdown

	drop := with(playing(0.9), func(o *patterns.Output) { o.Drop, o.Kick, o.Beat, o.BeatStrength = 1, 1, true, 1 })
	s := m.step(tick, drop)
	require.True(t, s.Change)
	assert.GreaterOrEqual(t, warmthOf(s.Home), 0.75)
	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 1, "the drop's colour shows at once, however soft the setting")
	assert.Less(t, s.Saturation, 60.0, "white-hot")
	assert.True(t, s.Accent)

	peak := run(m, 3*frame, playing(0.9))
	assert.Greater(t, peak.Brightness, before.Brightness+45)

	settled := run(m, time.Second, playing(0.9))
	assert.InDelta(t, baseSaturation, settled.Saturation, 2, "settling into the colour")
}

func TestSoftKickDropIsGentler(t *testing.T) {
	flash := func(kick float64) float64 {
		m := mapperWith(0)
		base := run(m, 6*time.Second, playing(0.3)).Brightness
		return m.step(tick, with(playing(0.5), func(o *patterns.Output) { o.Drop, o.Kick = 1, kick })).Brightness - base
	}
	assert.Greater(t, flash(1), flash(0.3)+15, "a strum after a pause is not a bass drop")
}

func TestPhraseStartStepsTheColour(t *testing.T) {
	m := mapperWith(gentle)
	m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Section = true }))
	before := run(m, 6*time.Second, playing(0.9))
	phrase := with(playing(0.9), func(o *patterns.Output) { o.PhraseStart = true })

	s := m.step(tick, phrase)
	require.True(t, s.Change)
	turn := math.Abs(hueDelta(before.Home, s.Home))
	assert.GreaterOrEqual(t, turn, phraseMinTurn)
	assert.LessOrEqual(t, turn, phraseMaxTurn, "a step to a neighbouring colour, not a new section's leap")

	run(m, time.Second, playing(0.9))
	assert.False(t, m.step(tick, phrase).Change, "not again so soon after a change")
}

func TestNoColourChangeDuringSilence(t *testing.T) {
	m := mapperWith(gentle)
	run(m, 6*time.Second, playing(0.9))
	quiet := patterns.Output{BeatInPhrase: -1}
	run(m, 2*time.Second, quiet)

	// The beat clock is still counting through the pause and reaches a phrase start.
	s := m.step(tick, with(quiet, func(o *patterns.Output) { o.PhraseStart = true }))
	assert.False(t, s.Change, "the colour must not change while nothing plays")
	assert.InDelta(t, minBrightness, s.Brightness, 0.5)
}

func TestNewMusicStartsOnAColourOfItsOwn(t *testing.T) {
	m := mapperWith(1)
	before := run(m, 6*time.Second, playing(0.5))
	run(m, 3*time.Second, patterns.Output{BeatInPhrase: -1})

	s := m.step(tick, with(playing(0.1), func(o *patterns.Output) { o.NewMusic = true }))
	assert.True(t, s.Change)
	assert.NotEqual(t, before.Home, s.Home)
	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 1, "there from its first frame")
}

func TestColourFollowsASectionThatWoundDown(t *testing.T) {
	m := mapperWith(gentle)
	run(m, 6*time.Second, playing(0.9))
	warm := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Section = true }))
	require.GreaterOrEqual(t, warmthOf(warm.Home), 0.75)
	run(m, 6*time.Second, playing(0.9))

	// The energy drains away with no clear break.
	s := run(m, mismatchTime-200*time.Millisecond, playing(0.2))
	assert.Equal(t, warm.Home, s.Home, "not before it has clearly lasted")
	run(m, 400*time.Millisecond, playing(0.2))
	s = m.step(tick, with(playing(0.2), func(o *patterns.Output) { o.Beat, o.Kick = true, 0.5 }))
	assert.True(t, s.Change, "on the next kick")
	assert.LessOrEqual(t, warmthOf(s.Home), 0.5)
}

func TestBuildUpBleachesTheColourAndLiftsTheLight(t *testing.T) {
	m := mapperWith(gentle)
	before := run(m, 3*time.Second, playing(0.5))
	built := run(m, time.Second, with(playing(0.5), func(o *patterns.Output) { o.Build = 1 }))

	assert.InDelta(t, before.Saturation-buildWhite, built.Saturation, 1)
	assert.Greater(t, built.Brightness, before.Brightness+15)
	assert.InDelta(t, 0, turnFrom(built.Home, built.Hue), 0.5)
}

func TestHueStaysOutOfYellowGreen(t *testing.T) {
	for _, s := range palette {
		for turn := -90.0; turn <= 90; turn += 5 {
			hue := wrapHue(s.hue + clearOfGap(s.hue, turn))
			assert.False(t, hue > gapLow && hue < gapHigh, "home %v turned %v lands on %v", s.hue, turn, hue)
		}
	}
	assert.InDelta(t, 30, clearOfGap(232, 30), 1, "far from the gap, turns are as asked")
	assert.InDelta(t, -30, clearOfGap(232, -30), 1)
	assert.Less(t, clearOfGap(34, 45), 24.0, "orange can only turn so far towards yellow")
	assert.InDelta(t, -45, clearOfGap(34, -45), 2, "but freely towards red")
}

func TestKickFramesAreAccents(t *testing.T) {
	m := mapperWith(gentle)
	assert.False(t, run(m, 3*time.Second, playing(0.9)).Accent, "steady music needs no accent")

	kick := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick, o.Beat, o.BeatStrength = 1, true, 1 }))
	assert.True(t, kick.Accent)
	assert.True(t, m.step(tick, playing(0.9)).Accent, "the flash is still rising toward its peak")
	assert.False(t, run(m, 200*time.Millisecond, playing(0.9)).Accent, "the fade can be rate-capped")
}

func TestPunchZeroLeavesOnlyLoudness(t *testing.T) {
	opts := DefaultOptions()
	opts.Punch = 0
	m := newLightMapper(opts)
	base := run(&m, 3*time.Second, playing(0.9)).Brightness
	hit := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Kick, o.Snare, o.Bass = 1, 1, 1 }))
	assert.InDelta(t, base, hit.Brightness, 0.5)
}

func TestSmoothHueTakesShortWayRound(t *testing.T) {
	assert.InDelta(t, 5, smoothHue(350, 20, 0.5), 1e-9)
	assert.InDelta(t, 345, smoothHue(10, 320, 0.5), 1e-9)
}

// onBeat is the music with a full kick on the beat in this frame.
func onBeat(energy float64) patterns.Output {
	return with(playing(energy), func(o *patterns.Output) { o.Kick, o.Beat, o.BeatStrength = 1, true, 1 })
}

// beatMapper is a mapper settled on a colour that suits an intense section.
func beatMapper(softness float64) *lightMapper {
	m := mapperWith(softness)
	m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Section = true }))
	run(m, 6*time.Second, playing(0.9))
	return m
}

func TestKickOnTheBeatStepsTheHueAndTheNextStepsItBack(t *testing.T) {
	m := beatMapper(0)
	beat := 469 * time.Millisecond

	m.step(tick, onBeat(0.9))
	held := run(m, beat-frame, playing(0.9))
	assert.InDelta(t, beatTurn, math.Abs(turnFrom(held.Home, held.Hue)), 1.5, "a neighbouring shade, held until the next beat")

	m.step(tick, onBeat(0.9))
	back := run(m, beat-frame, playing(0.9))
	assert.InDelta(t, 0, turnFrom(back.Home, back.Hue), 1, "home again")

	m.step(tick, onBeat(0.9))
	again := run(m, beat-frame, playing(0.9))
	assert.InDelta(t, turnFrom(held.Home, held.Hue), turnFrom(again.Home, again.Hue), 0.5, "the same shade each time")
}

func TestKickBetweenTheBeatsDoesNotStepTheHue(t *testing.T) {
	m := beatMapper(0)
	m.step(tick, with(onBeat(0.9), func(o *patterns.Output) { o.OffBeat = true }))
	s := run(m, 200*time.Millisecond, playing(0.9))
	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 1)
}

func TestBeatStepShrinksInCalmSections(t *testing.T) {
	step := func(energy float64) float64 {
		m := mapperWith(0)
		m.step(tick, with(playing(energy), func(o *patterns.Output) { o.Section = true }))
		run(m, 6*time.Second, playing(energy))
		m.step(tick, onBeat(energy))
		s := run(m, 200*time.Millisecond, playing(energy))
		return math.Abs(turnFrom(s.Home, s.Hue))
	}
	assert.InDelta(t, 0, step(0.25), 0.5, "calm: the beat only flashes")
	// Half the step, or a little less where it would turn towards yellow-green.
	half := step(0.5)
	assert.Greater(t, half, 0.3*beatTurn)
	assert.Less(t, half, 0.6*beatTurn)
	assert.InDelta(t, beatTurn, step(0.9), 1.5)
}

func TestBeatStepGoesHomeWhenTheKicksStop(t *testing.T) {
	m := beatMapper(gentle)
	m.step(tick, onBeat(0.9))
	s := run(m, time.Second, playing(0.9))
	assert.Greater(t, math.Abs(turnFrom(s.Home, s.Hue)), beatTurn-3, "held for a missed beat or two")
	s = run(m, time.Second, playing(0.9))
	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 1)
}

func TestBeatColourOffLeavesTheHueToChordsAndSnares(t *testing.T) {
	m := withoutBeatColour(0)
	m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Section = true }))
	run(m, 6*time.Second, playing(0.9))
	m.step(tick, onBeat(0.9))
	s := run(m, 200*time.Millisecond, playing(0.9))
	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 0.5)
}

func TestSnareDoesNotNudgeTheHueWhenTheBeatStepsIt(t *testing.T) {
	m := beatMapper(gentle)
	hit := m.step(tick, with(playing(0.9), func(o *patterns.Output) { o.Snare = 1 }))
	assert.InDelta(t, 0, turnFrom(hit.Home, hit.Hue), 0.5)
}

func TestNewColourStartsAtHome(t *testing.T) {
	m := beatMapper(0)
	m.step(tick, onBeat(0.9)) // stepped away
	m.step(tick, with(onBeat(0.9), func(o *patterns.Output) { o.Drop = 1 }))
	s := run(m, 200*time.Millisecond, playing(0.9))
	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 1, "a drop's colour is shown as chosen, not a shade off")
}

func TestColoursCanGlideWhileFlashesSnap(t *testing.T) {
	opts := DefaultOptions()
	opts.Softness, opts.Glide = 0, 1
	m := newLightMapper(opts)
	base := run(&m, 6*time.Second, playing(0.9))

	// A kick in the same frame as a new section.
	s := m.step(tick, with(onBeat(0.9), func(o *patterns.Output) { o.Section = true }))
	require.True(t, s.Change)
	assert.Greater(t, s.Brightness, base.Brightness+35, "the flash is at full height in its first frame")
	assert.Less(t, math.Abs(hueDelta(base.Hue, s.Hue)), 0.15*math.Abs(hueDelta(base.Home, s.Home)), "while the colour has only set off")

	half := run(&m, 300*time.Millisecond, playing(0.9))
	assert.Greater(t, math.Abs(turnFrom(half.Home, half.Hue)), 10.0, "still on its way 300 ms later")
	done := run(&m, 4*time.Second, playing(0.9))
	assert.InDelta(t, 0, turnFrom(done.Home, done.Hue), 1)
}

func TestColoursCanCutWhileFlashesSwell(t *testing.T) {
	opts := DefaultOptions()
	opts.Softness, opts.Glide = 1, 0
	m := newLightMapper(opts)
	base := run(&m, 6*time.Second, playing(0.9))

	s := m.step(tick, with(onBeat(0.9), func(o *patterns.Output) { o.Section = true }))
	assert.InDelta(t, 0, turnFrom(s.Home, s.Hue), 1, "the new colour is there at once")
	assert.Less(t, s.Brightness, base.Brightness+25, "while the flash is still swelling")
}
