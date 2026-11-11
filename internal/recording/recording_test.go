package recording

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rate  = 48000
	block = 1024
)

// tone is a block of a 440 Hz sine at amplitude 0.5, continuing from block i.
func tone(i int) []float64 {
	out := make([]float64, block)
	for j := range out {
		out[j] = 0.5 * math.Sin(2*math.Pi*440*float64(i*block+j)/rate)
	}
	return out
}

func record(t *testing.T, path string, blocks []int64) {
	t.Helper()
	r, err := Create(path, Details{Device: "BlackHole 2ch", SampleRate: rate, FrameSize: block})
	require.NoError(t, err)
	start := time.Unix(1000, 0)
	for _, seq := range blocks {
		r.Audio(tone(int(seq)), seq, start.Add(time.Duration(seq+1)*block*time.Second/rate))
	}
	require.NoError(t, r.Close())
}

func TestRecordingRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "song")
	record(t, path, []int64{0, 1, 2, 3})

	rec, err := Load(path + ".wav")
	require.NoError(t, err)
	assert.Equal(t, "BlackHole 2ch", rec.Device)
	assert.Equal(t, rate, rec.SampleRate)
	assert.Equal(t, block, rec.FrameSize)
	assert.Zero(t, rec.Gaps)
	assert.Equal(t, time.Unix(1000, 0).UTC(), rec.Started.UTC(), "the start is when the first block began")
	assert.Empty(t, rec.Marks)
	require.Len(t, rec.Audio, 4*block)
	for i := 0; i < 4; i++ {
		for j, v := range tone(i) {
			require.InDelta(t, v, rec.Audio[i*block+j], 1.0/32767, "sample %d of block %d", j, i)
		}
	}
}

func TestDroppedBlocksBecomeSilence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song")
	record(t, path, []int64{0, 1, 4, 5}) // the pipeline dropped blocks 2 and 3

	rec, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, 2, rec.Gaps)
	require.Len(t, rec.Audio, 6*block, "timing stays right")
	for _, v := range rec.Audio[2*block : 4*block] {
		require.Zero(t, v)
	}
	assert.InDelta(t, tone(4)[100], rec.Audio[4*block+100], 1.0/32767)
}

func TestMarksAreSavedAfterTheFact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song")
	record(t, path, []int64{0, 1})

	require.NoError(t, SaveMarks(path+".json", []Mark{{T: 51.4, Label: "drop"}, {T: 165.9, Label: "drop"}}))
	rec, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, []Mark{{T: 51.4, Label: "drop"}, {T: 165.9, Label: "drop"}}, rec.Marks)
	assert.Len(t, rec.Audio, 2*block, "the audio is untouched")

	require.NoError(t, SaveMarks(path, nil))
	rec, err = Load(path)
	require.NoError(t, err)
	assert.Empty(t, rec.Marks)
}

func TestRecordingCutShortStillLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song")
	r, err := Create(path, Details{SampleRate: rate, FrameSize: block})
	require.NoError(t, err)
	r.Audio(tone(0), 0, time.Now())
	r.Audio(tone(1), 1, time.Now())
	require.NoError(t, r.buf.Flush()) // killed before Close: the WAV sizes are still 0
	require.NoError(t, writeDetails(path+".json", Details{Version: Version, SampleRate: rate, FrameSize: block}))

	rec, err := Load(path)
	require.NoError(t, err)
	assert.Len(t, rec.Audio, 2*block)
}

func TestLoadRejectsOldOrForeignFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "old.json"), []byte(`{"version":1}`), 0o644))
	_, err := Load(filepath.Join(dir, "old"))
	assert.ErrorContains(t, err, "record it again")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.json"), []byte(`not json`), 0o644))
	_, err = Load(filepath.Join(dir, "notes"))
	assert.Error(t, err)
}

func TestPaths(t *testing.T) {
	for _, p := range []string{"rec/song", "rec/song.wav", "rec/song.json"} {
		audio, details := Paths(p)
		assert.Equal(t, "rec/song.wav", audio)
		assert.Equal(t, "rec/song.json", details)
	}
}
