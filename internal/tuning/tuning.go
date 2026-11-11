// Package tuning holds the settings that shape how the light reacts, in one
// file both the live controller (--tuning) and the replay workbench use, so
// what is tuned offline is what the strip runs.
package tuning

import (
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
)

// Settings are the tunable settings, in units that read well in a file.
type Settings struct {
	BeatThreshold     float64 `json:"beat_threshold"`
	MinBeatStrength   float64 `json:"min_beat_strength"`
	MinBeatIntervalMS float64 `json:"min_beat_interval_ms"`
	BassPeakDecayS    float64 `json:"bass_peak_decay_s"`
	PhraseBeats       int     `json:"phrase_beats"`
	DropRatio         float64 `json:"drop_ratio"`
	DropContextS      float64 `json:"drop_context_s"`
	DropCooldownS     float64 `json:"drop_cooldown_s"`
	SectionChange     float64 `json:"section_change"`
	SectionGapS       float64 `json:"section_gap_s"`
	SilenceDB         float64 `json:"silence_db"`
	Softness          float64 `json:"softness"`
	Glide             float64 `json:"glide"`
	Punch             float64 `json:"punch"`
	Colour            float64 `json:"colour"`
	BeatColour        float64 `json:"beat_colour"`
	MaxRate           float64 `json:"max_rate"`
}

// Default returns the built-in settings.
func Default() Settings {
	a := patterns.DefaultOptions()
	return Settings{
		BeatThreshold:     a.BeatThreshold,
		MinBeatStrength:   a.MinBeatStrength,
		MinBeatIntervalMS: float64(a.MinBeatInterval.Milliseconds()),
		BassPeakDecayS:    a.BassPeakDecay.Seconds(),
		PhraseBeats:       a.PhraseBeats,
		DropRatio:         a.DropRatio,
		DropContextS:      a.DropContext.Seconds(),
		DropCooldownS:     a.DropCooldown.Seconds(),
		SectionChange:     a.SectionChange,
		SectionGapS:       a.SectionGap.Seconds(),
		SilenceDB:         a.SilenceDB,
		Softness:          controller.DefaultSoftness,
		Glide:             controller.DefaultGlide,
		Punch:             controller.DefaultPunch,
		Colour:            controller.DefaultColour,
		BeatColour:        controller.DefaultBeatColour,
		MaxRate:           controller.DefaultMaxRate,
	}
}

// Analyzer returns the settings for following the music.
func (s Settings) Analyzer() patterns.Options {
	seconds := func(v float64) time.Duration { return time.Duration(v * float64(time.Second)) }
	o := patterns.DefaultOptions()
	o.BeatThreshold = s.BeatThreshold
	o.MinBeatStrength = s.MinBeatStrength
	o.MinBeatInterval = time.Duration(s.MinBeatIntervalMS * float64(time.Millisecond))
	o.BassPeakDecay = seconds(s.BassPeakDecayS)
	o.PhraseBeats = s.PhraseBeats
	o.DropRatio = s.DropRatio
	o.DropContext = seconds(s.DropContextS)
	o.DropCooldown = seconds(s.DropCooldownS)
	o.SectionChange = s.SectionChange
	o.SectionGap = seconds(s.SectionGapS)
	o.SilenceDB = s.SilenceDB
	return o
}

// Light returns the light mapping settings.
func (s Settings) Light() controller.Options {
	return controller.Options{Softness: s.Softness, Glide: s.Glide, Punch: s.Punch, Colour: s.Colour, BeatColour: s.BeatColour, MaxRate: s.MaxRate}
}

// Param describes a setting for the workbench's controls.
type Param struct {
	Key   string  `json:"key"` // the JSON name in Settings
	Label string  `json:"label"`
	Help  string  `json:"help"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Step  float64 `json:"step"`
	Group string  `json:"group"`
}

// Flag is the name of the setting's command-line flag: softness,
// beat-colour, ...
func (p Param) Flag() string { return strings.ReplaceAll(p.Key, "_", "-") }

// Params lists the settings in the order the workbench shows them.
var Params = []Param{
	{"softness", "Softness", "How gently the brightness moves. 0: flashes jump in and blink out. 1: they swell and fade slowly.", 0, 1, 0.05, "Light"},
	{"glide", "Colour glide", "How gently the colour moves. 0: colours cut from one to the next. 1: they drift slowly. A drop's colour always shows at once.", 0, 1, 0.05, "Light"},
	{"punch", "Punch", "How deep the flashes on kicks and snares go. 0: none, the light only follows loudness.", 0, 1.5, 0.05, "Light"},
	{"colour", "Colour movement", "How far chords, melody and snares move the hue from a section's home colour. 0: one colour per section.", 0, 2, 0.05, "Light"},
	{"beat_colour", "Beat colour", "How far each kick on the beat steps the hue, to a neighbouring shade and back on the next beat, in intense sections. 0: off, and snares nudge the hue instead.", 0, 2, 0.05, "Light"},
	{"max_rate", "Max updates per second", "Cap on colour updates sent to the strip (beat flashes skip it). 0: no cap.", 0, 50, 1, "Light"},
	{"beat_threshold", "Kick threshold", "How many times its recent average the bass onset strength must reach to count as a kick. Higher: fewer, surer kicks.", 1.5, 8, 0.25, "Kicks"},
	{"min_beat_strength", "Minimum kick strength", "Kicks weaker than this (graded against recent kicks) are ignored, such as offbeat bass notes.", 0, 0.9, 0.01, "Kicks"},
	{"min_beat_interval_ms", "Minimum kick gap (ms)", "Kicks closer than this to the last one are ignored.", 60, 400, 10, "Kicks"},
	{"bass_peak_decay_s", "Kick memory (s)", "How long the strongest recent kick sets the bar for full strength.", 0.25, 10, 0.25, "Kicks"},
	{"section_change", "Section change", "How far the last second or two (loudness, bass, brightness, how busy the drums are) must move from the seconds before to count as a new section, which changes the colour. Lower: more changes.", 0.4, 3, 0.05, "Sections"},
	{"section_gap_s", "Section gap (s)", "The shortest time between two section changes.", 2, 30, 1, "Sections"},
	{"phrase_beats", "Phrase length (beats)", "Beats per phrase; within a long section the colour takes a small step at each phrase start.", 4, 64, 4, "Sections"},
	{"drop_ratio", "Drop ratio", "A kick is a drop when its bass is this many times anything in the two and a half beats before it: the bass coming back. Lower catches softer drops, and more false ones.", 1.5, 10, 0.25, "Drops"},
	{"drop_context_s", "Full drop after (s)", "A drop is graded by how long the bass was away, reaching full strength at this long.", 1, 10, 0.5, "Drops"},
	{"drop_cooldown_s", "Drop cooldown (s)", "After a drop, no other can follow for this long.", 1, 30, 1, "Drops"},
	{"silence_db", "Silence level (dBFS)", "Input quieter than this is silence, however long it lasts: set it above the input's noise with nothing playing and below the quietest music. Quiet passages above it are judged against the music around them.", -100, -30, 1, "Input"},
}

// Load reads settings from path. Settings missing from the file keep their
// defaults.
func Load(path string) (Settings, error) {
	s := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return s, eris.Wrap(err, "read tuning")
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, eris.Wrapf(err, "%s is not a tuning file", path)
	}
	return s, s.Validate()
}

// LoadOrDefault is Load, except that a file that doesn't exist (nothing has
// been tuned yet) means the defaults. found reports whether there was a file.
func LoadOrDefault(path string) (s Settings, found bool, err error) {
	s, err = Load(path)
	if eris.Is(err, fs.ErrNotExist) {
		return Default(), false, nil
	}
	return s, err == nil, err
}

// Save writes s to path.
func Save(path string, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return eris.Wrap(err, "encode tuning")
	}
	return eris.Wrap(os.WriteFile(path, append(data, '\n'), 0o644), "write tuning")
}

// Validate checks every setting is within its Param range.
func (s Settings) Validate() error {
	values := s.Values()
	for _, p := range Params {
		if v := values[p.Key]; v < p.Min || v > p.Max {
			return eris.Errorf("%s is %v; it must be between %v and %v", p.Key, v, p.Min, p.Max)
		}
	}
	return nil
}

// Values maps each setting's key (its JSON name, as in Params) to its value.
func (s Settings) Values() map[string]float64 {
	var m map[string]float64
	data, _ := json.Marshal(s) // a flat struct of numbers: cannot fail
	_ = json.Unmarshal(data, &m)
	return m
}

// With returns s with the settings in changes, by key, set to those values.
func (s Settings) With(changes map[string]float64) (Settings, error) {
	values := s.Values()
	for key, v := range changes {
		if _, ok := values[key]; !ok {
			return s, eris.Errorf("no setting called %s", key)
		}
		values[key] = v
	}
	data, err := json.Marshal(values)
	if err == nil {
		err = json.Unmarshal(data, &s) // fails for a fraction where a whole number is needed
	}
	return s, eris.Wrap(err, "change settings")
}
