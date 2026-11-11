package workbench

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/recording"
	"github.com/cybre/yeelight-music-sync/internal/replay"
	"github.com/cybre/yeelight-music-sync/internal/tuning"
)

// newServer serves a workbench (see newWorkbench).
func newServer(t *testing.T) (*httptest.Server, string, string) {
	t.Helper()
	wb, dir, tuningPath := newWorkbench(t)
	srv := httptest.NewServer(wb.Handler())
	t.Cleanup(srv.Close)
	return srv, dir, tuningPath
}

// newWorkbench returns a workbench for a directory holding one recording
// ("kicks": 8 s of kicks at 128 bpm, marked at 2 s).
func newWorkbench(t *testing.T) (*Server, string, string) {
	t.Helper()
	dir := t.TempDir()
	const rate, block = 48000, 1024
	rec, err := recording.Create(filepath.Join(dir, "kicks"), recording.Details{SampleRate: rate, FrameSize: block})
	require.NoError(t, err)
	mono := make([]float64, block)
	for b := 0; (b+1)*block <= 8*rate; b++ {
		for j := range mono {
			since := math.Mod(float64(b*block+j)/rate, 60.0/128)
			mono[j] = 0.8 * math.Exp(-since/0.05) * math.Sin(2*math.Pi*50*since)
		}
		rec.Audio(mono, int64(b), time.Unix(1000, 0).Add(time.Duration(b+1)*block*time.Second/rate))
	}
	require.NoError(t, rec.Close())
	require.NoError(t, recording.SaveMarks(filepath.Join(dir, "kicks"), []recording.Mark{{T: 2, Label: "drop"}}))

	tuningPath := filepath.Join(dir, "tuning.json")
	wb, err := New(dir, tuningPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	return wb, dir, tuningPath
}

// sameReplay reports whether two results are one replay, not two alike.
func sameReplay(a, b replay.Result) bool { return &a.Frames[0] == &b.Frames[0] }

func TestReplaysAreKept(t *testing.T) {
	wb, _, _ := newWorkbench(t)
	run := func(set tuning.Settings) replay.Result {
		r, ok := wb.run("kicks", set)
		require.True(t, ok)
		return r
	}
	saved := tuning.Default()
	tried := saved
	tried.Punch = 0

	baseline := run(saved)
	assert.True(t, sameReplay(baseline, run(saved)), "the same settings: the same replay, not another")

	first := run(tried)
	assert.False(t, sameReplay(baseline, first), "other settings: another replay")
	assert.NotEqual(t, baseline.Frames, first.Frames)
	assert.True(t, sameReplay(first, run(tried)))

	// However many settings are tried, the saved ones' replay stays.
	next := tried
	next.Punch = 1.5
	second := run(next)
	assert.True(t, sameReplay(baseline, run(saved)))
	assert.True(t, sameReplay(second, run(next)))
	again := run(tried)
	assert.False(t, sameReplay(first, again), "only the latest tried is kept: this one is replayed again")
	assert.Equal(t, first.Frames, again.Frames, "to the same result")
}

func TestSavingTheTriedSettingsKeepsTheirReplay(t *testing.T) {
	wb, _, _ := newWorkbench(t)
	tried := tuning.Default()
	tried.Punch = 0
	before, _ := wb.run("kicks", tried)

	srv := httptest.NewServer(wb.Handler())
	t.Cleanup(srv.Close)
	require.Equal(t, http.StatusNoContent, do(t, "PUT", srv.URL+"/api/tuning", tried).StatusCode)

	after, _ := wb.run("kicks", tried)
	assert.True(t, sameReplay(before, after), "now the saved settings' replay: not worked out again")
	other, _ := wb.run("kicks", tuning.Default())
	after, _ = wb.run("kicks", tried)
	assert.False(t, sameReplay(other, after))
	assert.True(t, sameReplay(before, after), "and it stays while others are tried")
}

func TestKeptReplaysShowTheMarksOfTheMoment(t *testing.T) {
	srv, _, _ := newServer(t)
	replayed := func() timeline {
		return decode[timeline](t, do(t, "POST", srv.URL+"/api/replay/kicks", tuning.Default()))
	}
	require.Len(t, replayed().Summary.Marks, 1)

	marks := []recording.Mark{{T: 2, Label: "drop"}, {T: 5, Label: "build"}}
	require.Equal(t, http.StatusNoContent, do(t, "PUT", srv.URL+"/api/marks/kicks", marks).StatusCode)
	assert.Len(t, replayed().Summary.Marks, 2, "a kept replay is scored against the marks as they are now")
}

func TestConcurrentRequestsShareOneReplay(t *testing.T) {
	wb, _, _ := newWorkbench(t)
	results := make([]replay.Result, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = wb.run("kicks", tuning.Default())
		}()
	}
	wg.Wait()
	for _, r := range results[1:] {
		assert.True(t, sameReplay(results[0], r))
	}
}

func do(t *testing.T, method, url string, body any) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, url, rd)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func decode[T any](t *testing.T, res *http.Response) T {
	t.Helper()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var v T
	require.NoError(t, json.NewDecoder(res.Body).Decode(&v))
	return v
}

func TestPageAndState(t *testing.T) {
	srv, _, _ := newServer(t)
	res := do(t, "GET", srv.URL+"/", nil)
	page, _ := io.ReadAll(res.Body)
	assert.Contains(t, string(page), "Light Tuning Workbench")

	st := decode[struct {
		Songs  []songInfo      `json:"songs"`
		Params []tuning.Param  `json:"params"`
		Saved  tuning.Settings `json:"saved"`
	}](t, do(t, "GET", srv.URL+"/api/state", nil))
	require.Len(t, st.Songs, 1)
	assert.Equal(t, "kicks", st.Songs[0].Name)
	assert.InDelta(t, 8, st.Songs[0].Duration, 0.05)
	assert.Equal(t, []recording.Mark{{T: 2, Label: "drop"}}, st.Songs[0].Marks)
	assert.Equal(t, tuning.Params, st.Params)
	assert.Equal(t, tuning.Default(), st.Saved, "no tuning file: the defaults")
}

func TestReplayFollowsTheSettings(t *testing.T) {
	srv, _, _ := newServer(t)
	tl := decode[timeline](t, do(t, "POST", srv.URL+"/api/replay/kicks", tuning.Default()))
	n := len(tl.Colour)
	assert.Positive(t, n)
	for _, series := range []int{len(tl.Bright), len(tl.Home), len(tl.Bass), len(tl.Beat), len(tl.Snare), len(tl.Hat), len(tl.Loud), len(tl.Energy),
		len(tl.Harmony), len(tl.Melody), len(tl.Build), len(tl.Novelty), len(tl.Tempo), len(tl.InPhrase)} {
		assert.Equal(t, n, series)
	}
	assert.InDelta(t, 17, tl.Summary.Beats, 2)

	flat := tuning.Default()
	flat.Punch = 0
	flatter := decode[timeline](t, do(t, "POST", srv.URL+"/api/replay/kicks", flat))
	assert.Greater(t, slices.Max(tl.Bright), slices.Max(flatter.Bright)+20, "without punch the kicks don't flash")

	assert.Equal(t, http.StatusNotFound, do(t, "POST", srv.URL+"/api/replay/nope", tuning.Default()).StatusCode)
	bad := tuning.Default()
	bad.Softness = 3
	assert.Equal(t, http.StatusBadRequest, do(t, "POST", srv.URL+"/api/replay/kicks", bad).StatusCode)
}

func TestScoreCoversEverySong(t *testing.T) {
	srv, _, _ := newServer(t)
	scores := decode[[]songScore](t, do(t, "POST", srv.URL+"/api/score", tuning.Default()))
	require.Len(t, scores, 1)
	assert.Equal(t, "kicks", scores[0].Name)
	assert.Len(t, scores[0].Summary.Marks, 1)
}

func TestMarksAreSavedToTheRecording(t *testing.T) {
	srv, dir, _ := newServer(t)
	marks := []recording.Mark{{T: 5.5, Label: "drop"}, {T: 1.25, Label: "mark"}}
	assert.Equal(t, http.StatusNoContent, do(t, "PUT", srv.URL+"/api/marks/kicks", marks).StatusCode)

	rec, err := recording.Load(filepath.Join(dir, "kicks"))
	require.NoError(t, err)
	assert.Equal(t, []recording.Mark{{T: 1.25, Label: "mark"}, {T: 5.5, Label: "drop"}}, rec.Marks, "sorted by time")

	for _, bad := range [][]recording.Mark{
		{{T: -1, Label: "drop"}},
		{{T: 99, Label: "drop"}}, // past the end
		{{T: 1, Label: ""}},
		{{T: 1, Label: strings.Repeat("x", maxLabel+1)}},
	} {
		assert.Equal(t, http.StatusBadRequest, do(t, "PUT", srv.URL+"/api/marks/kicks", bad).StatusCode, "%+v", bad)
	}
	assert.Equal(t, http.StatusNotFound, do(t, "PUT", srv.URL+"/api/marks/nope", marks).StatusCode)
}

func TestTuningIsSaved(t *testing.T) {
	srv, _, tuningPath := newServer(t)
	s := tuning.Default()
	s.BeatThreshold = 1.7
	assert.Equal(t, http.StatusNoContent, do(t, "PUT", srv.URL+"/api/tuning", s).StatusCode)
	loaded, err := tuning.Load(tuningPath)
	require.NoError(t, err)
	assert.Equal(t, s, loaded)

	st := decode[struct {
		Saved tuning.Settings `json:"saved"`
	}](t, do(t, "GET", srv.URL+"/api/state", nil))
	assert.Equal(t, s, st.Saved)

	s.BeatThreshold = 0
	assert.Equal(t, http.StatusBadRequest, do(t, "PUT", srv.URL+"/api/tuning", s).StatusCode)
}

func TestAudioSupportsSeeking(t *testing.T) {
	srv, _, _ := newServer(t)
	req, err := http.NewRequest("GET", srv.URL+"/audio/kicks", nil)
	require.NoError(t, err)
	req.Header.Set("Range", "bytes=44-99")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, http.StatusPartialContent, res.StatusCode)
	body, _ := io.ReadAll(res.Body)
	assert.Len(t, body, 56)
}

func TestNewNeedsRecordings(t *testing.T) {
	_, err := New(t.TempDir(), "tuning.json", slog.New(slog.NewTextHandler(io.Discard, nil)))
	assert.ErrorContains(t, err, "no recordings")
}
