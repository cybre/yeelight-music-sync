package main

import (
	"flag"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/tuning"
)

func TestSettingsResolution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tuning.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"softness": 0.8, "max_rate": 12, "beat_threshold": 2.5}`), 0o644))

	parse := func(args ...string) runtimeOptions {
		cfg, err := parseFlags(flag.NewFlagSet("controller", flag.ContinueOnError), args)
		require.NoError(t, err)
		return cfg
	}

	// No file: the defaults, with the flags given.
	s, err := parse("--softness", "0.3", "--punch=0.7", "--max-rate", "15", "--drop-cooldown-s", "2").settings()
	require.NoError(t, err)
	assert.Equal(t, 0.3, s.Softness)
	assert.Equal(t, 0.7, s.Punch)
	assert.Equal(t, 15.0, s.MaxRate)
	assert.Equal(t, 2.0, s.DropCooldownS, "every setting has a flag")
	assert.Equal(t, tuning.Default().BeatThreshold, s.BeatThreshold)

	s, err = parse().settings()
	require.NoError(t, err)
	assert.Equal(t, tuning.Default(), s)

	// A file: its values, unless a flag was given explicitly.
	s, err = parse("--tuning", path, "--max-rate", "20").settings()
	require.NoError(t, err)
	assert.Equal(t, 0.8, s.Softness, "from the file: --softness was not given")
	assert.Equal(t, 20.0, s.MaxRate, "--max-rate overrides the file")
	assert.Equal(t, tuning.Default().Punch, s.Punch, "not in the file, not given: the default")
	assert.Equal(t, 2.5, s.BeatThreshold)

	_, err = parse("--tuning", filepath.Join(t.TempDir(), "missing.json")).settings()
	assert.Error(t, err)

	_, err = parse("--punch", "9").settings()
	assert.ErrorContains(t, err, "punch", "out of range")
}

func TestEverySettingHasAFlag(t *testing.T) {
	fs := flag.NewFlagSet("controller", flag.ContinueOnError)
	_, err := parseFlags(fs, nil)
	require.NoError(t, err)
	for _, p := range tuning.Params {
		f := fs.Lookup(p.Flag())
		require.NotNil(t, f, p.Key)
		assert.Contains(t, f.Usage, p.Help)
	}

	fs = flag.NewFlagSet("controller", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	_, err = parseFlags(fs, []string{"--softness", "soft"})
	assert.Error(t, err, "not a number")
}

func TestLevels(t *testing.T) {
	sine := make([]float64, 4800)
	for i := range sine {
		sine[i] = 0.5 * math.Sin(2*math.Pi*float64(i)/48)
	}
	rms, peak := levels(sine)
	assert.InDelta(t, -9.03, rms, 0.05, "a sine's RMS is 3 dB below its peak")
	assert.InDelta(t, -6.02, peak, 0.05)

	rms, peak = levels(make([]float64, 100))
	assert.True(t, math.IsInf(rms, -1) && math.IsInf(peak, -1), "silence")
}
