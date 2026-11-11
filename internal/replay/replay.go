// Package replay runs recordings (see package recording) through the whole
// pipeline offline (audio analysis, beat detection, light mapping and the
// writer's rate cap) and scores what the light did against the marks.
package replay

import (
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/recording"
	"github.com/cybre/yeelight-music-sync/internal/tuning"
)

// Marks labelled DropLabel are matched one-to-one with detected drops from
// DropBefore before the mark to DropAfter after it: a drop is confirmed a
// beat or two after its first hit. Detected drops left over are false.
//
// Other marks are matched by a colour change from MatchBefore before them to
// MatchAfter after. Marks are set by hand, so the light can change slightly
// before a mark.
const (
	DropLabel   = "drop"
	DropBefore  = time.Second
	DropAfter   = 2 * time.Second
	MatchBefore = time.Second
	MatchAfter  = 4 * time.Second
)

// Workers is how many recordings to load and analyse at once: each holds its
// decoded audio (some 170 MB for seven minutes) until it has been analysed.
const Workers = 4

// Analyze runs the audio analysis over a recording, block by block as the
// live pipeline does. It is the slow part of a replay and doesn't depend on
// the tuning, so its result can be reused across replays.
func Analyze(rec recording.Recording) []dsp.Features {
	n := rec.FrameSize
	analyzer := dsp.NewAnalyzer(float64(rec.SampleRate), n)
	block := dsp.FrameDuration(n, float64(rec.SampleRate))
	frames := make([]dsp.Features, 0, len(rec.Audio)/n)
	for i := 0; i+n <= len(rec.Audio); i += n {
		// Live, a block is timestamped when it arrives: at its end.
		frames = append(frames, analyzer.Process(rec.Audio[i:i+n], rec.Started.Add(time.Duration(i/n+1)*block)))
	}
	return frames
}

// Result is a replayed recording.
type Result struct {
	Name     string
	Start    time.Time                // when the recording's audio starts
	Features []dsp.Features           // the analysed audio (see Analyze)
	Frames   []controller.ReplayFrame // what each of Features led to
	Marks    []recording.Mark
}

// Run replays a recording, given its analysed audio (see Analyze), with the
// given settings.
func Run(name string, rec recording.Recording, features []dsp.Features, s tuning.Settings) Result {
	return Result{
		Name:     name,
		Start:    rec.Started,
		Features: features,
		Frames:   controller.Replay(features, s.Analyzer(), s.Light()),
		Marks:    rec.Marks,
	}
}

// FrameDuration is how long one frame lasts; 0 if there are none.
func (r Result) FrameDuration() time.Duration {
	if len(r.Features) == 0 {
		return 0
	}
	return r.Features[0].FrameDuration
}

// at is the time of frame i in the recording, in seconds.
func (r Result) at(i int) float64 { return r.Features[i].Timestamp.Sub(r.Start).Seconds() }

// ColourChanges are the times the home colour changed, in seconds.
func (r Result) ColourChanges() []float64 {
	var out []float64
	for i, f := range r.Frames {
		if f.Light.Change {
			out = append(out, r.at(i))
		}
	}
	return out
}

// SectionChanges are the times a new section was detected, in seconds.
func (r Result) SectionChanges() []float64 {
	var out []float64
	for i, f := range r.Frames {
		if f.Music.Section {
			out = append(out, r.at(i))
		}
	}
	return out
}

// MarkScore is how the light responded to one mark.
type MarkScore struct {
	Label   string
	At      float64 // seconds
	Matched bool
	Offset  float64 // seconds from the mark to its detected drop (drop marks) or nearest colour change, if matched
}

// Summary describes a replay.
type Summary struct {
	Name          string
	Duration      float64 // seconds
	Frames        int
	Beats         int
	ClockStarts   []float64 // when the beat clock (re)started, in seconds
	Tempo         float64   // median bpm while the clock ran; 0 if it never did
	ColourChanges int
	Sections      int       // new sections detected (drops not counted)
	Drops         []float64 // when drops were detected, in seconds
	SentPerSecond float64
	UrgentShare   float64 // share of sent colours that carried an accent (a kick, a snare, a colour change)
	Marks         []MarkScore
	FalseDrops    []float64 // detected drops that match no drop mark, in seconds
	Score         Score
}

// Score is how a replay did, in numbers to compare settings by.
type Score struct {
	DropsHit       int     // drop marks with a detected drop
	DropMarks      int     // drop marks
	FalseDrops     int     // detected drops that match no drop mark
	DropDelay      float64 // median seconds from a drop mark to its detected drop; 0 if none was hit
	OthersHit      int     // other marks with a colour change
	OtherMarks     int     // other marks
	BeatsPerMinute float64 // kicks detected per minute
}

// score sums up the marks, drops and beats of s.
func (s Summary) score() Score {
	sc := Score{FalseDrops: len(s.FalseDrops)}
	var delays []float64
	for _, m := range s.Marks {
		if m.Label != DropLabel {
			sc.OtherMarks++
			if m.Matched {
				sc.OthersHit++
			}
			continue
		}
		sc.DropMarks++
		if m.Matched {
			delays = append(delays, m.Offset)
		}
	}
	sc.DropsHit, sc.DropDelay = len(delays), median(delays)
	if s.Duration > 0 {
		sc.BeatsPerMinute = float64(s.Beats) / s.Duration * 60
	}
	return sc
}

// median sorts xs and returns the middle one, or the mean of the middle two
// if there is an even number; 0 if there are none.
func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	slices.Sort(xs)
	mid := len(xs) / 2
	if len(xs)%2 == 1 {
		return xs[mid]
	}
	return (xs[mid-1] + xs[mid]) / 2
}

// Summarize computes the summary and scores the marks.
func (r Result) Summarize() Summary {
	s := Summary{Name: r.Name, Frames: len(r.Frames)}
	if len(r.Frames) == 0 {
		return s
	}
	s.Duration = r.at(len(r.Frames) - 1)

	var tempos []float64
	sent, urgent := 0, 0
	running := false
	for i, f := range r.Frames {
		if f.Music.Beat {
			s.Beats++
		}
		if f.Music.Drop > 0 {
			s.Drops = append(s.Drops, r.at(i))
		}
		if f.Music.Tempo > 0 {
			tempos = append(tempos, f.Music.Tempo)
			if !running {
				s.ClockStarts = append(s.ClockStarts, r.at(i))
			}
		}
		running = f.Music.Tempo > 0
		if f.Sent {
			sent++
			if f.Light.Accent {
				urgent++
			}
		}
	}
	s.Tempo = median(tempos)
	if s.Duration > 0 {
		s.SentPerSecond = float64(sent) / s.Duration
	}
	if sent > 0 {
		s.UrgentShare = float64(urgent) / float64(sent)
	}

	changes := r.ColourChanges()
	s.ColourChanges = len(changes)
	s.Sections = len(r.SectionChanges())
	used := make([]bool, len(s.Drops))
	for _, m := range r.Marks {
		score := MarkScore{Label: m.Label, At: m.T}
		if m.Label == DropLabel {
			if i := nearest(s.Drops, used, m.T, DropBefore, DropAfter); i >= 0 {
				used[i] = true
				score.Matched, score.Offset = true, s.Drops[i]-m.T
			}
		} else if i := nearest(changes, nil, m.T, MatchBefore, MatchAfter); i >= 0 {
			score.Matched, score.Offset = true, changes[i]-m.T
		}
		s.Marks = append(s.Marks, score)
	}
	for i, at := range s.Drops {
		if !used[i] {
			s.FalseDrops = append(s.FalseDrops, at)
		}
	}
	s.Score = s.score()
	return s
}

// nearest returns the index of the event nearest to t, from before ahead of
// it to after past it, skipping those already used; -1 if there is none.
func nearest(events []float64, used []bool, t float64, before, after time.Duration) int {
	best := -1
	for i, e := range events {
		off := e - t
		if (used != nil && used[i]) || off < -before.Seconds() || off > after.Seconds() {
			continue
		}
		if best < 0 || math.Abs(off) < math.Abs(events[best]-t) {
			best = i
		}
	}
	return best
}

// WriteText prints summaries, with totals per mark label when there are
// several recordings.
func WriteText(w io.Writer, summaries []Summary) {
	for _, s := range summaries {
		fmt.Fprintf(w, "%s  (%s, %d frames)\n", s.Name, fmtDuration(s.Duration), s.Frames)
		fmt.Fprintf(w, "  beats       %d (%.0f/min)\n", s.Beats, s.Score.BeatsPerMinute)
		if s.Tempo > 0 {
			fmt.Fprintf(w, "  beat clock  %.1f bpm, started at %s\n", s.Tempo, times(s.ClockStarts))
		} else {
			fmt.Fprintf(w, "  beat clock  never started\n")
		}
		fmt.Fprintf(w, "  colours     %d changes (%d new sections) · %.1f sent/s, %.0f%% carrying an accent\n", s.ColourChanges, s.Sections, s.SentPerSecond, 100*s.UrgentShare)
		fmt.Fprintf(w, "  drops       %d detected %s\n", len(s.Drops), times(s.Drops))
		for _, m := range s.Marks {
			switch {
			case m.Label == DropLabel && m.Matched:
				fmt.Fprintf(w, "  %-11s %s  detected %+.2fs\n", m.Label, fmtDuration(m.At), m.Offset)
			case m.Label == DropLabel:
				fmt.Fprintf(w, "  %-11s %s  MISSED\n", m.Label, fmtDuration(m.At))
			case m.Matched:
				fmt.Fprintf(w, "  %-11s %s  colour change %+.2fs\n", m.Label, fmtDuration(m.At), m.Offset)
			default:
				fmt.Fprintf(w, "  %-11s %s  no colour change within %s..+%s\n", m.Label, fmtDuration(m.At), fmtDuration(-MatchBefore.Seconds()), fmtDuration(MatchAfter.Seconds()))
			}
		}
		if len(s.FalseDrops) > 0 {
			fmt.Fprintf(w, "  false drops %d %s\n", len(s.FalseDrops), times(s.FalseDrops))
		}
		fmt.Fprintln(w)
	}
	writeTotals(w, summaries)
}

// writeTotals prints, per mark label, how many marks were matched and how
// far off the light was, over all recordings.
func writeTotals(w io.Writer, summaries []Summary) {
	byLabel := map[string][]MarkScore{}
	for _, s := range summaries {
		for _, m := range s.Marks {
			byLabel[m.Label] = append(byLabel[m.Label], m)
		}
	}
	if len(summaries) < 2 {
		return
	}
	labels := slices.Sorted(maps.Keys(byLabel))
	fmt.Fprintln(w, "all recordings")
	hits, marks, falses := 0, 0, 0
	for _, s := range summaries {
		hits, marks, falses = hits+s.Score.DropsHit, marks+s.Score.DropMarks, falses+s.Score.FalseDrops
	}
	fmt.Fprintf(w, "  drops       %d/%d detected, %d false\n", hits, marks, falses)
	for _, l := range labels {
		var offsets []float64
		for _, m := range byLabel[l] {
			if m.Matched {
				offsets = append(offsets, m.Offset)
			}
		}
		line := fmt.Sprintf("  %-11s %d/%d matched", l, len(offsets), len(byLabel[l]))
		if l == DropLabel {
			line = fmt.Sprintf("  %-11s offsets of the detected ones", l)
			if len(offsets) == 0 {
				continue
			}
		}
		if len(offsets) > 0 {
			mid := median(offsets) // which sorts them
			line += fmt.Sprintf(", median %+.2fs, range %+.2fs..%+.2fs", mid, offsets[0], offsets[len(offsets)-1])
		}
		fmt.Fprintln(w, line)
	}
}

// times lists seconds as m:ss.s, comma-separated.
func times(secs []float64) string {
	out := make([]string, len(secs))
	for i, at := range secs {
		out[i] = fmtDuration(at)
	}
	return strings.Join(out, ", ")
}

// fmtDuration formats seconds as m:ss.s.
func fmtDuration(sec float64) string {
	sign := ""
	if sec < 0 {
		sign, sec = "-", -sec
	}
	sec = math.Round(sec*10) / 10 // so 59.98 s reads 1:00.0, not 0:60.0
	return fmt.Sprintf("%s%d:%04.1f", sign, int(sec)/60, math.Mod(sec, 60))
}
