package tuning

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
)

func TestDefaultsMatchTheBuiltInSettings(t *testing.T) {
	d := Default()
	assert.Equal(t, patterns.DefaultOptions(), d.Analyzer())
	assert.Equal(t, controller.DefaultOptions(), d.Light())
	assert.NoError(t, d.Validate(), "defaults must be within the slider ranges")
}

func TestEveryParamIsASetting(t *testing.T) {
	values := Default().Values()
	assert.Len(t, Params, len(values))
	for _, p := range Params {
		_, ok := values[p.Key]
		assert.True(t, ok, "%s is not a field of Settings", p.Key)
		assert.Less(t, p.Min, p.Max, p.Key)
		assert.Positive(t, p.Step, p.Key)
	}
}

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tuning.json")
	s := Default()
	s.BeatThreshold, s.MinBeatIntervalMS, s.Softness, s.Punch = 2.5, 200, 0.2, 0.6
	require.NoError(t, Save(path, s))

	loaded, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, s, loaded)
	assert.Equal(t, 2.5, loaded.Analyzer().BeatThreshold)
	assert.Equal(t, 0.2, loaded.Light().Softness)
	assert.Equal(t, 0.6, loaded.Light().Punch)
}

func TestMissingSettingsKeepTheirDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tuning.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"softness": 0.8}`), 0o644))
	s, err := Load(path)
	require.NoError(t, err)
	want := Default()
	want.Softness = 0.8
	assert.Equal(t, want, s)
}

func TestWith(t *testing.T) {
	s, err := Default().With(map[string]float64{"softness": 0.8, "phrase_beats": 16})
	require.NoError(t, err)
	want := Default()
	want.Softness, want.PhraseBeats = 0.8, 16
	assert.Equal(t, want, s)

	_, err = Default().With(map[string]float64{"sofness": 0.8})
	assert.ErrorContains(t, err, "sofness")
	_, err = Default().With(map[string]float64{"phrase_beats": 7.5})
	assert.Error(t, err, "beats come whole")
}

func TestFlagNames(t *testing.T) {
	assert.Equal(t, "softness", Param{Key: "softness"}.Flag())
	assert.Equal(t, "min-beat-interval-ms", Param{Key: "min_beat_interval_ms"}.Flag())
}

func TestLoadOrDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tuning.json")
	s, found, err := LoadOrDefault(path)
	require.NoError(t, err)
	assert.False(t, found)
	assert.Equal(t, Default(), s, "no file yet: the defaults")

	require.NoError(t, os.WriteFile(path, []byte(`{"softness": 0.8}`), 0o644))
	s, found, err = LoadOrDefault(path)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, 0.8, s.Softness)

	require.NoError(t, os.WriteFile(path, []byte(`not json`), 0o644))
	_, _, err = LoadOrDefault(path)
	assert.Error(t, err, "a broken file is an error, not the defaults")
}

func TestOutOfRangeSettingsAreRejected(t *testing.T) {
	s := Default()
	s.BeatThreshold = 0
	assert.ErrorContains(t, s.Validate(), "beat_threshold")
	assert.Error(t, Save(filepath.Join(t.TempDir(), "tuning.json"), s))
}
