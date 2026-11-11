// Package patterns works out what the music is doing from the per-frame
// measurements of package dsp: which drums hit, how loud and how intense it
// is, where the harmony and the melody are going, how fast it is, and when a
// new section starts. Its Output describes the music only; package
// controller decides what the light does with it.
package patterns

import (
	"math"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// Options tunes the behaviour of the Analyzer.
type Options struct {
	// BeatThreshold is how many times its recent average the bass onset
	// strength must exceed to count as a kick.
	BeatThreshold float64
	// MinBeatStrength drops kicks much weaker than the strongest recent one,
	// such as offbeat bass notes between kicks.
	MinBeatStrength float64
	// MinBeatInterval is the shortest time between two kicks.
	MinBeatInterval time.Duration
	// BassPeakDecay is how long the strongest recent kick sets the bar for
	// full strength.
	BassPeakDecay time.Duration
	// PhraseBeats is how many clock beats make a phrase (32 = eight 4/4 bars).
	PhraseBeats int

	// A drop is a kick that brings the bass back: its bass is at least
	// DropRatio times anything in the two and a half beats before it (or more).
	// How long the bass was away grades the drop, up to DropContext for a
	// full one. After a drop, another can't follow for DropCooldown.
	DropRatio    float64
	DropContext  time.Duration
	DropCooldown time.Duration

	// SectionChange is how far the character of the last second or two
	// (loudness, bass, brightness, how busy the drums are) must move from
	// that of the seconds before it to count as a new section. 1 is roughly
	// a 6 dB change in loudness, or the drums coming in.
	SectionChange float64
	// SectionGap is the shortest time between two section changes.
	SectionGap time.Duration

	// SilenceDB is the level, in dB below full scale, under which the input
	// is silence whatever came before: the noise of an input with nothing
	// playing. It should sit between that noise and the quietest music.
	// Music above it is judged against the music around it as usual.
	SilenceDB float64
}

// Output describes what the music is doing in one frame.
type Output struct {
	// Kick, Snare and Hat are the strengths (0..1) of drum hits sounding in
	// this frame, 0 when there is none: a hit in the bass, in the mid-range
	// (snares, claps, plucked and struck notes) and in the treble (hi-hats,
	// cymbals). A hit whose attack straddles two frames reports in both, the
	// second at least as strong as the first.
	Kick, Snare, Hat float64
	// Beat is true on the frame a kick starts; BeatStrength is its strength.
	Beat         bool
	BeatStrength float64

	// OffBeat is true for a kick that falls between the beats of the running
	// beat clock: a syncopated kick or a bass note, rather than the pulse.
	OffBeat bool

	// Audible is false during silence; the rest of the Output then holds
	// its last values or zero.
	Audible bool
	// NewMusic is true on the frame sound returns after a long silence (or
	// first starts): it may be a different song, so loudness, key and the
	// rest are measured afresh from here.
	NewMusic bool
	// Level follows the sound's envelope (rising at once, falling as the
	// sound fades); Loudness is its average over about half a second. Both
	// are 0..1 on a 30 dB scale below the loudest the music has recently been.
	Level    float64
	Loudness float64
	// Bass is the bass level now, 0..1 against its recent peak: it stays up
	// while a bass note is held.
	Bass float64
	// Energy is how intense the section is, 0..1: loud, bassy and busy
	// passages are high, sparse and quiet ones low. It moves over seconds.
	Energy float64
	// Harmony is where the current chord sits relative to the music's tonal
	// centre, -1..1: chords a fifth or two apart are neighbours, and the same
	// chord always gives the same value. 0 when no chord is clear.
	Harmony float64
	// Melody is the pitch of the most prominent voice against its recent
	// average, -1 (a fifth or more below) .. +1 (a fifth or more above).
	// 0 when there is no clear voice.
	Melody float64

	Tempo        float64 // beats per minute; 0 until the beat clock is running
	PhraseStart  bool    // the beat clock started a phrase this frame
	BeatInPhrase int     // 0-based position in the phrase, -1 if the clock is not running

	// Section is true when the music has changed character: a new section
	// (verse to chorus, the drums coming in or dropping out).
	Section bool
	// Drop is above 0 on the kick that brings the bass back after it has
	// been away (see Options.DropRatio): from about 0.4 after a beat or two
	// without bass up to 1 after a breakdown of DropContext or longer. The
	// beat clock counts its phrases from it.
	Drop float64
	// Build is how strongly a build-up is under way, 0..1: the sound getting
	// steadily brighter and busier for several seconds.
	Build float64

	// Novelty is how far the last second or two is from the seconds before,
	// in the units of Options.SectionChange (shown in the workbench).
	Novelty float64
}

const (
	// Loudness is measured on a scale of loudnessRange dB below a reference:
	// the loudest the music has been lately. The reference rises to a louder
	// passage within a second or two (a single click barely moves it) and
	// falls back over referenceDecay, so a song's quiet sections stay quiet
	// for their whole length.
	loudnessRange  = 30.0
	referenceRise  = time.Second
	referenceDecay = 60 * time.Second
	referenceFloor = 5e-4 // about -66 dBFS: the lowest the reference falls (what is noise: Options.SilenceDB)
	silenceLevel   = 0.05 // loudness below this is silence

	loudnessSmoothing = 400 * time.Millisecond
	levelRelease      = 250 * time.Millisecond

	// songGap is how long a silence must last for what follows to be treated
	// as different music: the references start afresh.
	songGap = 2 * time.Second
	// settleTime is how long after such a silence the averages follow the
	// new music quickly instead of being compared against.
	settleTime = 1500 * time.Millisecond

	bassPeakDecay = 6 * time.Second
	// A bass this far below the overall level is weak however it compares
	// with its own peak.
	bassShare = 0.3

	energySmoothing = 2 * time.Second

	// A kick's strength is settled over kickRiseFrames frames (see kickHit),
	// against the bass level of the bassBeforeTime before it. It is reported
	// again when it has grown by kickGrowth. minLiftRoom keeps a small rise
	// on top of bass that is already near its peak from counting as a big one.
	kickRiseFrames = 3
	bassBeforeTime = 150 * time.Millisecond
	kickGrowth     = 0.05
	minLiftRoom    = 0.3

	// A kick can become a drop while its bass is still rising, for this many
	// frames from its start.
	dropAttackFrames = 3
	// The bass must have been away for dropAwayBeats beats (dropAwayNoClock
	// when the tempo is unknown) and return at dropShare of the loudness
	// reference or more.
	dropAwayBeats   = 2.5
	dropAwayNoClock = 2 * time.Second
	dropShare       = 0.25
	dropMinStrength = 0.4
	// Right after a drop the energy is at least dropEnergy of the highest it
	// has recently been, and dropEnergyFloor if its kick is a full-strength one.
	dropEnergy      = 0.9
	dropEnergyFloor = 0.8
)

// kWeights approximate how loud each dsp.Range sounds for its level: deep
// bass counts for less than its level suggests, the presence range for more.
var kWeights = [dsp.NumRanges]float64{0.4, 1, 1.6, 1.6}

// kickHit follows the latest kick while it reaches its strength.
type kickHit struct {
	started  bool    // false until the first kick
	frames   int     // frames since it started
	before   float64 // the bass level just before it
	onset    float64 // the strength of its onset
	reported float64 // the strength reported for it so far
}

// Analyzer follows the music frame by frame. Not safe for concurrent use.
type Analyzer struct {
	opts Options

	kick, snare, hat onsetDetector
	kickRate         dsp.Rate
	snareRate        dsp.Rate
	hatRate          dsp.Rate

	slow      float64 // level averaged over loudnessSmoothing
	envelope  float64 // level with instant attack and levelRelease
	reference float64
	silence   float64 // Options.SilenceDB as a level
	silentFor time.Duration
	settling  time.Duration // time left of settleTime

	kickOffBeat bool // the latest kick fell between the clock's beats
	hit         kickHit
	bassBefore  float64 // the bass level (as Output.Bass) over the last moment

	bassPeak   float64
	energy     float64
	energyPeak float64 // the highest the energy has recently been

	tonal  tonalTracker
	melody melodyTracker
	tempo  tempoTracker
	sect   sectionTracker

	// The bass of the last DropContext, before this frame: a ring buffer.
	history    []float64
	historyAt  int
	historyN   int
	attack     int     // frames left in which the last kick can still become a drop
	attackAge  int     // frames since that kick started
	attackPeak float64 // the loudest its bass has been
	attackKick float64 // its strength as a kick
	plainKick  bool    // this frame settled that the last kick is not a drop
	lastDrop   time.Time
}

// DefaultOptions returns the built-in settings: the place to start from when
// changing some.
func DefaultOptions() Options {
	return Options{
		BeatThreshold:   3,
		MinBeatStrength: 0.15,
		MinBeatInterval: 160 * time.Millisecond,
		BassPeakDecay:   2 * time.Second,
		PhraseBeats:     32,
		DropRatio:       3,
		DropContext:     4 * time.Second,
		DropCooldown:    4 * time.Second,
		SectionChange:   1,
		SectionGap:      6 * time.Second,
		SilenceDB:       -70,
	}
}

// NewAnalyzer returns a ready-to-use Analyzer. The options are used as
// given, zeros included (a MinBeatStrength of 0 ignores no kick), so start
// from DefaultOptions rather than an empty Options.
func NewAnalyzer(opts Options) *Analyzer {
	if opts.PhraseBeats < 1 {
		panic("patterns: PhraseBeats must be at least 1 (start from DefaultOptions)")
	}
	return &Analyzer{
		opts: opts,
		kick: onsetDetector{
			threshold:   opts.BeatThreshold,
			floor:       0.12,
			minGap:      opts.MinBeatInterval,
			memory:      opts.BassPeakDecay,
			minStrength: opts.MinBeatStrength,
		},
		snare:     onsetDetector{threshold: 3, floor: 0.12, minGap: 100 * time.Millisecond, memory: 3 * time.Second, minStrength: 0.2},
		hat:       onsetDetector{threshold: 2.5, floor: 0.15, minGap: 60 * time.Millisecond, memory: 3 * time.Second, minStrength: 0.2},
		kickRate:  dsp.Rate{Window: 2 * time.Second},
		snareRate: dsp.Rate{Window: 2 * time.Second},
		hatRate:   dsp.Rate{Window: 2 * time.Second},
		reference: referenceFloor,
		silence:   math.Pow(10, opts.SilenceDB/20),
		silentFor: songGap, // the first sound is new music
		tempo:     tempoTracker{phraseBeats: opts.PhraseBeats},
		sect:      sectionTracker{threshold: opts.SectionChange, gap: opts.SectionGap},
	}
}

// Process takes the next frame's measurements and returns what the music is
// doing in it.
func (a *Analyzer) Process(f dsp.Features) Output {
	ts, dt := f.Timestamp, f.FrameDuration
	var out Output

	// Loudness.
	level := 0.0
	for r, l := range f.Level {
		level += kWeights[r] * l * l
	}
	level = math.Sqrt(level)
	// An idle input's noise is no sound at all. Without this, once the
	// reference has fallen to its floor in a long silence, the noise would
	// be measured against it and taken for quiet music.
	if level < a.silence {
		level = 0
	}
	// Silence is judged frame by frame, so that its length is known exactly;
	// music after a long one is measured afresh.
	switch quiet := loudnessOf(level, a.reference) < silenceLevel; {
	case quiet:
		a.silentFor += dt
	case a.silentFor >= songGap:
		a.newMusic(level)
		out.NewMusic = true
		a.silentFor = 0
	default:
		a.silentFor = 0
	}
	a.slow += dsp.EMAAlpha(dt, loudnessSmoothing) * (level - a.slow)
	a.envelope = max(level, a.envelope*dsp.Decay(dt, levelRelease))
	if a.slow > a.reference {
		a.reference += dsp.EMAAlpha(dt, referenceRise) * (a.slow - a.reference)
	} else {
		a.reference = max(a.slow, a.reference*dsp.Decay(dt, referenceDecay))
	}
	if a.settling > 0 {
		// New music: its first frames (often a single hit) don't set the bar.
		a.reference = a.slow
	}
	a.reference = max(a.reference, referenceFloor)
	out.Loudness = loudnessOf(a.slow, a.reference)
	// A hit's peak is well above the average level the reference follows.
	out.Level = loudnessOf(a.envelope/2, a.reference)
	out.Audible = out.Loudness >= silenceLevel

	settling := a.settling > 0
	if settling && out.Audible {
		a.settling -= dt
	}

	// Drums.
	var kickStart bool
	out.Kick, kickStart = a.kick.step(f.Flux[dsp.Low], dt)
	var snareStart, hatStart bool
	out.Snare, snareStart = a.snare.step(f.Flux[dsp.Presence], dt)
	out.Hat, hatStart = a.hat.step(f.Flux[dsp.Air], dt)
	if !out.Audible {
		out.Kick, out.Snare, out.Hat, kickStart, snareStart, hatStart = 0, 0, 0, false, false, false
	}
	onsetStrength := out.Kick // how sharply the kick starts, which the beat clock goes by
	kicks := a.kickRate.Step(kickStart, dt)
	snares := a.snareRate.Step(snareStart, dt)
	hats := a.hatRate.Step(hatStart, dt)

	// Bass.
	bass := f.Level[dsp.Low]
	a.bassPeak = max(bass, a.bassPeak*dsp.Decay(dt, bassPeakDecay))
	out.Bass = utils.Clamp(bass/max(a.bassPeak, bassShare*a.reference, 1e-9), 0.0, 1.0)

	// A kick is as strong as its onset is sharp, or as far as it lifts the
	// bass towards its recent peak, whichever is more. Over a held bass
	// note (an 808 line) a kick's onset is blunted, and by a different
	// amount each time, while the bass still jumps to the same level: going
	// by the onset alone made equal kicks flash unequally. The bass takes a
	// frame or two to get there, so the kick is reported again as it grows.
	if kickStart {
		a.hit = kickHit{started: true, before: a.bassBefore}
	}
	if a.hit.started && a.hit.frames < kickRiseFrames {
		a.hit.frames++
		a.hit.onset = max(a.hit.onset, out.Kick)
		lift := utils.Clamp((out.Bass-a.hit.before)/max(1-a.hit.before, minLiftRoom), 0.0, 1.0)
		if strength := max(a.hit.onset, lift); strength > a.hit.reported+kickGrowth || kickStart {
			out.Kick, a.hit.reported = strength, strength
		} else {
			out.Kick = 0
		}
	}
	a.bassBefore += dsp.EMAAlpha(dt, bassBeforeTime) * (out.Bass - a.bassBefore)
	out.Beat, out.BeatStrength = kickStart, 0
	if kickStart {
		out.BeatStrength = out.Kick
	}

	// Harmony and melody.
	out.Harmony = a.tonal.step(f, out.Audible, settling, dt)
	out.Melody = a.melody.step(f, out.Audible, dt)

	// Structure.
	out.Drop = a.detectDrop(ts, out.Kick, kickStart, bass, a.reference, a.tempo.beatPeriod(), dt)
	if out.Drop > 0 {
		a.tempo.phraseFrom(ts)
	}
	clockRunning := a.tempo.running
	clock := a.tempo.update(ts, kickStart, onsetStrength)
	if kickStart {
		// A kick the running clock did not count as one of its beats.
		a.kickOffBeat = clockRunning && !clock.beat
	}
	out.OffBeat = out.Kick > 0 && a.kickOffBeat
	out.Tempo = a.tempo.bpm()
	out.PhraseStart = clock.phraseStart
	out.BeatInPhrase = clock.beatInPhrase

	desc := descriptor{
		termLoudness: dbBelow(a.slow, a.reference),
		termBass:     dbBelow(bass, a.reference),
		termAir:      dbBelow(f.Level[dsp.Air], a.reference),
		termCentroid: f.Centroid,
		termKicks:    kicks,
		termDrums:    snares + hats,
	}
	sect := a.sect.step(desc, out.Audible, settling, out.Drop > 0, a.plainKick, dt)
	out.Section, out.Novelty, out.Build = sect.change, sect.novelty, sect.build

	target := energyOf(out.Loudness, a.sect.bassShort(), kicks, snares+hats)
	if !out.Audible {
		target = 0
	}
	a.energy += dsp.EMAAlpha(dt, energySmoothing) * (target - a.energy)
	if out.NewMusic {
		a.energy = target // as it starts, rather than rising from nothing
	}
	if out.Drop > 0 {
		// A drop is intense from its first kick: about as intense as this
		// music has been at its height, and no less than its kick is hard.
		a.energy = max(a.energy, target, dropEnergy*a.energyPeak, dropEnergyFloor*(1+a.attackKick)/2)
	}
	a.energyPeak = max(a.energy, a.energyPeak*dsp.Decay(dt, referenceDecay))
	out.Energy = a.energy
	return out
}

// loudnessOf maps a level onto 0..1 over loudnessRange dB below reference.
func loudnessOf(level, reference float64) float64 {
	return utils.Clamp(1+dbBelow(level, reference)/loudnessRange, 0.0, 1.0)
}

// dbBelow is level in dB relative to reference: negative below it.
func dbBelow(level, reference float64) float64 {
	return 20 * math.Log10(max(level, 1e-9)/reference)
}

// energyOf rates how intense the music is from how loud it is, how much bass
// it has (in dB below the loudness reference) and how busy the drums are (in
// hits per second).
func energyOf(loudness, bassDB, kicks, drums float64) float64 {
	// Loudness sets the scale: 12 dB below the reference is already calm.
	loud := utils.Clamp((loudness-0.5)/0.5, 0.0, 1.0)
	bass := utils.Clamp(1+bassDB/24, 0.0, 1.0)
	busy := utils.Clamp(kicks/2+drums/8, 0.0, 1.0)
	return utils.Clamp(loud*(0.5+0.3*bass+0.2*busy), 0.0, 1.0)
}

// newMusic restarts the references after a long silence: what follows may be
// a different song, at a different level, in a different key.
func (a *Analyzer) newMusic(level float64) {
	a.slow, a.envelope = level, level
	a.reference = max(level, referenceFloor)
	a.settling = settleTime
	a.bassPeak = 0
	a.energy, a.energyPeak = 0, 0
	a.tonal = tonalTracker{}
	a.melody = melodyTracker{}
	a.sect.reset()
	a.historyN, a.historyAt = 0, 0
}

// detectDrop reports the strength of a drop on a kick sounding in this frame
// (see Output.Drop), 0 if there is none, and adds the frame's bass to the
// history later kicks are compared with. period is the beat period, 0 if
// unknown.
func (a *Analyzer) detectDrop(ts time.Time, kick float64, kickStart bool, bass, reference float64, period, dt time.Duration) float64 {
	if a.history == nil {
		a.history = make([]float64, max(1, int(math.Round(float64(a.opts.DropContext)/float64(max(dt, time.Millisecond))))))
	}
	switch {
	case kickStart:
		a.attack, a.attackAge, a.attackPeak, a.attackKick = dropAttackFrames, 0, 0, kick
	case kick > 0 && a.attackAge < 2*dropAttackFrames:
		a.attack = dropAttackFrames // the kick is still growing
		a.attackKick = max(a.attackKick, kick)
	}
	strength := 0.0
	a.plainKick = false
	if a.attack > 0 {
		// The bass reaches its level a frame or two after the kick starts.
		elapsed := a.attackAge
		a.attack--
		a.attackAge++
		a.attackPeak = max(a.attackPeak, bass)
		// How long ago the bass was last within reach of this kick's level.
		away := a.historyN
		for back := elapsed + 1; back <= a.historyN; back++ {
			if a.history[(a.historyAt-back+len(a.history))%len(a.history)]*a.opts.DropRatio > a.attackPeak {
				away = back - elapsed - 1
				break
			}
		}
		minAway := dropAwayBeats * period.Seconds()
		if period <= 0 {
			minAway = dropAwayNoClock.Seconds()
		}
		awayFor := float64(away) * dt.Seconds()
		full := a.opts.DropContext.Seconds()
		switch {
		case awayFor < minAway || a.historyN < len(a.history) && away == a.historyN:
			// The bass was here a moment ago, or there is too little history to tell.
		case a.attackPeak < dropShare*reference:
			// Too faint to be the bass coming back.
		case !a.lastDrop.IsZero() && ts.Sub(a.lastDrop) < a.opts.DropCooldown:
		default:
			strength = dropMinStrength + (1-dropMinStrength)*utils.Clamp((awayFor-minAway)/max(full-minAway, 1e-9), 0.0, 1.0)
			a.lastDrop, a.attack = ts, 0
		}
		// Once the kick can no longer become a drop, it is an ordinary one.
		a.plainKick = a.attack == 0 && strength == 0
	}

	a.history[a.historyAt] = bass
	a.historyAt = (a.historyAt + 1) % len(a.history)
	a.historyN = min(a.historyN+1, len(a.history))
	return strength
}
