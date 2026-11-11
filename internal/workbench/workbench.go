// Package workbench serves a local web page for tuning the light against
// recordings: play a song with a playhead over the replayed timeline, mark
// the moments the light should react to, move sliders for every tuning
// setting and see the result and scores at once, and save the settings for
// the live controller.
package workbench

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/rotisserie/eris"
	"golang.org/x/sync/errgroup"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
	"github.com/cybre/yeelight-music-sync/internal/recording"
	"github.com/cybre/yeelight-music-sync/internal/replay"
	"github.com/cybre/yeelight-music-sync/internal/tuning"
	"github.com/cybre/yeelight-music-sync/internal/utils"
)

//go:embed index.html
var indexHTML []byte

// maxLabel is the longest mark label accepted.
const maxLabel = 32

type song struct {
	rec      recording.Recording // without its audio: the page plays the file
	duration float64             // seconds
	features []dsp.Features
	// Two replays are kept, since the page asks for the same one several
	// times over (the timeline, the scores, the light, and again on every
	// play, seek and change of marks): the one with the saved settings,
	// which the scores are compared against, and the latest with any others,
	// those being tried. Either may be nil.
	saved, tried *replayed
}

// replayed is a song replayed with some settings. It is worked out once, by
// whoever asks first; the others wait for it.
type replayed struct {
	set    tuning.Settings
	once   sync.Once
	result replay.Result // without marks, which can change
}

// replayWith returns the song's replay with set, which may still have to be
// worked out; saved are the settings in the tuning file. Call it with
// Server.mu held.
func (sg *song) replayWith(set, saved tuning.Settings) *replayed {
	kept := &sg.tried
	if set == saved {
		kept = &sg.saved
		if sg.tried != nil && sg.tried.set == set {
			sg.saved, sg.tried = sg.tried, nil // what was being tried has been saved
		}
	}
	if *kept == nil || (*kept).set != set {
		*kept = &replayed{set: set}
	}
	return *kept
}

// Server is the workbench. Create it with New and serve it with Handler.
type Server struct {
	tuningPath string
	logger     *slog.Logger

	songs map[string]*song // by name: the recording's file name without extension
	names []string         // sorted

	mu    sync.Mutex      // guards the songs' marks and replays, and saved
	saved tuning.Settings // as in the tuning file

	player player // sends the playing song's colours to the strip, if connected
}

// New loads every recording in dir (and analyses its audio) and the tuning
// file at tuningPath; a missing tuning file means the defaults.
func New(dir, tuningPath string, logger *slog.Logger) (*Server, error) {
	saved, _, err := tuning.LoadOrDefault(tuningPath)
	if err != nil {
		return nil, err
	}
	s := &Server{tuningPath: tuningPath, logger: logger, songs: map[string]*song{}, saved: saved}
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, eris.Wrap(err, "list recordings")
	}
	songs := make([]*song, len(paths)) // nil where a recording was skipped
	var g errgroup.Group
	g.SetLimit(replay.Workers)
	for i, p := range paths {
		g.Go(func() error {
			rec, err := recording.Load(p)
			if err != nil {
				logger.Warn("skipping", slog.String("file", p), slog.String("reason", err.Error()))
				return nil
			}
			sg := &song{duration: float64(len(rec.Audio)) / float64(rec.SampleRate), features: replay.Analyze(rec)}
			rec.Audio = nil
			sg.rec = rec
			songs[i] = sg
			return nil
		})
	}
	_ = g.Wait()
	for i, sg := range songs {
		if sg == nil {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(paths[i]), ".json")
		s.songs[name] = sg
		s.names = append(s.names, name)
		logger.Info("loaded recording", slog.String("name", name), slog.Int("marks", len(sg.rec.Marks)))
	}
	slices.Sort(s.names)
	if len(s.names) == 0 {
		return nil, eris.Errorf("no recordings in %s (record one with: go run ./cmd/controller --record %s/song)", dir, dir)
	}
	return s, nil
}

// Handler returns the workbench's HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("POST /api/replay/{song}", s.replay)
	mux.HandleFunc("POST /api/score", s.score)
	mux.HandleFunc("PUT /api/marks/{song}", s.saveMarks)
	mux.HandleFunc("PUT /api/tuning", s.saveTuning)
	mux.HandleFunc("GET /audio/{song}", s.audio)
	mux.HandleFunc("GET /api/strip", s.stripState)
	mux.HandleFunc("POST /api/strip/play", s.stripPlay)
	mux.HandleFunc("POST /api/strip/pause", s.stripPause)
	mux.HandleFunc("POST /api/strip/sync", s.stripSync)
	return mux
}

type songInfo struct {
	Name     string           `json:"name"`
	Duration float64          `json:"duration"`
	Marks    []recording.Mark `json:"marks"`
	Gaps     int              `json:"gaps"`
}

func (s *Server) state(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	songs := make([]songInfo, 0, len(s.names))
	for _, name := range s.names {
		sg := s.songs[name]
		songs = append(songs, songInfo{
			Name:     name,
			Duration: sg.duration,
			Marks:    sg.rec.Marks,
			Gaps:     sg.rec.Gaps,
		})
	}
	writeJSON(w, map[string]any{
		"songs":      songs,
		"params":     tuning.Params,
		"defaults":   tuning.Default(),
		"saved":      s.saved,
		"tuningPath": s.tuningPath,
		"dropLabel":  replay.DropLabel,
		"dropWindow": [2]float64{replay.DropBefore.Seconds(), replay.DropAfter.Seconds()},
	})
}

// lookup returns the song named in the request, or writes a 404.
func (s *Server) lookup(w http.ResponseWriter, r *http.Request) (*song, bool) {
	sg, ok := s.songs[r.PathValue("song")]
	if !ok {
		notFound(w)
	}
	return sg, ok
}

func notFound(w http.ResponseWriter) {
	http.Error(w, "no such recording", http.StatusNotFound)
}

// run replays the named song with the given settings and its marks as they
// are now. ok is false if there is no such song. The result's frames are
// shared with other callers: don't change them.
func (s *Server) run(name string, set tuning.Settings) (result replay.Result, ok bool) {
	sg, ok := s.songs[name]
	if !ok {
		return result, false
	}
	s.mu.Lock()
	rec, r := sg.rec, sg.replayWith(set, s.saved)
	s.mu.Unlock()
	r.once.Do(func() { r.result = replay.Run(name, rec, sg.features, set) })
	result = r.result
	result.Marks = rec.Marks
	return result, true
}

// readSettings decodes and validates settings from the request body.
func readSettings(w http.ResponseWriter, r *http.Request) (tuning.Settings, bool) {
	set := tuning.Default()
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&set); err != nil {
		http.Error(w, "bad settings: "+err.Error(), http.StatusBadRequest)
		return set, false
	}
	if err := set.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return set, false
	}
	return set, true
}

func (s *Server) replay(w http.ResponseWriter, r *http.Request) {
	set, ok := readSettings(w, r)
	if !ok {
		return
	}
	result, ok := s.run(r.PathValue("song"), set)
	if !ok {
		notFound(w)
		return
	}
	writeJSON(w, timelineOf(result))
}

type songScore struct {
	Name    string         `json:"name"`
	Summary replay.Summary `json:"summary"`
}

func (s *Server) score(w http.ResponseWriter, r *http.Request) {
	set, ok := readSettings(w, r)
	if !ok {
		return
	}
	scores := make([]songScore, len(s.names))
	var wg sync.WaitGroup
	for i, name := range s.names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, _ := s.run(name, set)
			scores[i] = songScore{Name: name, Summary: result.Summarize()}
		}()
	}
	wg.Wait()
	writeJSON(w, scores)
}

func (s *Server) saveMarks(w http.ResponseWriter, r *http.Request) {
	var marks []recording.Mark
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&marks); err != nil {
		http.Error(w, "bad marks: "+err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sg, ok := s.lookup(w, r)
	if !ok {
		return
	}
	for _, m := range marks {
		if m.T < 0 || m.T > sg.duration || math.IsNaN(m.T) || m.Label == "" || len(m.Label) > maxLabel {
			http.Error(w, fmt.Sprintf("bad mark %+v", m), http.StatusBadRequest)
			return
		}
	}
	slices.SortFunc(marks, func(a, b recording.Mark) int { return cmp.Compare(a.T, b.T) })
	if err := recording.SaveMarks(sg.rec.DetailsPath, marks); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sg.rec.Marks = marks
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) saveTuning(w http.ResponseWriter, r *http.Request) {
	set, ok := readSettings(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := tuning.Save(s.tuningPath, set); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.saved = set
	s.logger.Info("saved tuning", slog.String("path", s.tuningPath))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) audio(w http.ResponseWriter, r *http.Request) {
	if sg, ok := s.lookup(w, r); ok {
		http.ServeFile(w, r, sg.rec.AudioPath) // supports range requests, so seeking works
	}
}

// timeline is what the page draws for a replay. Series hold one value per frame.
type timeline struct {
	Frame    float64        `json:"frame"` // seconds per frame
	Colour   []string       `json:"colour"`
	Bright   []int          `json:"bright"`  // 0..100, as shown
	Home     []int          `json:"home"`    // the section's home hue
	Bass     []float64      `json:"bass"`    // 0..1, relative to the loudest bass
	Beat     []float64      `json:"beat"`    // kick strength, 0 without a kick
	Snare    []float64      `json:"snare"`   // snare strength, 0 without one
	Hat      []float64      `json:"hat"`     // hi-hat strength, 0 without one
	Loud     []float64      `json:"loud"`    // 0..1
	Energy   []float64      `json:"energy"`  // 0..1
	Harmony  []float64      `json:"harmony"` // -1..1
	Melody   []float64      `json:"melody"`  // -1..1
	Build    []float64      `json:"build"`   // 0..1
	Novelty  []float64      `json:"novelty"` // in units of the section change setting
	Tempo    []float64      `json:"tempo"`
	InPhrase []int          `json:"inPhrase"`
	Changes  []float64      `json:"changes"`  // colour changes, seconds
	Sections []float64      `json:"sections"` // section changes, seconds
	Summary  replay.Summary `json:"summary"`
}

func timelineOf(r replay.Result) timeline {
	sum := r.Summarize()
	t := timeline{Frame: r.FrameDuration().Seconds(), Changes: r.ColourChanges(), Sections: r.SectionChanges(), Summary: sum}
	maxBass := 1e-9
	for _, f := range r.Features {
		maxBass = max(maxBass, f.Level[dsp.Low])
	}
	onset := func(started bool, strength float64) float64 {
		if !started {
			return 0
		}
		return round3(strength)
	}
	var (
		prev  patterns.Output
		shown controller.Colour
		hex   string
	)
	for i, f := range r.Frames {
		m := f.Music
		if i == 0 || f.Shown != shown { // the colour only changes when one is sent
			shown = f.Shown
			hex = utils.HexFromHSV(float64(shown.Hue), float64(shown.Saturation)/100, float64(shown.Brightness)/100)
		}
		t.Colour = append(t.Colour, hex)
		t.Bright = append(t.Bright, f.Shown.Brightness)
		t.Home = append(t.Home, int(math.Round(f.Light.Home)))
		t.Bass = append(t.Bass, round3(r.Features[i].Level[dsp.Low]/maxBass))
		t.Beat = append(t.Beat, onset(m.Beat, m.BeatStrength))
		t.Snare = append(t.Snare, onset(m.Snare > 0 && prev.Snare == 0, m.Snare))
		t.Hat = append(t.Hat, onset(m.Hat > 0 && prev.Hat == 0, m.Hat))
		t.Loud = append(t.Loud, round3(m.Loudness))
		t.Energy = append(t.Energy, round3(m.Energy))
		t.Harmony = append(t.Harmony, round3(m.Harmony))
		t.Melody = append(t.Melody, round3(m.Melody))
		t.Build = append(t.Build, round3(m.Build))
		t.Novelty = append(t.Novelty, round3(m.Novelty))
		t.Tempo = append(t.Tempo, math.Round(m.Tempo*10)/10)
		t.InPhrase = append(t.InPhrase, m.BeatInPhrase)
		prev = m
	}
	return t
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Warn("write response", slog.String("error", err.Error()))
	}
}
