// Package recording saves what the controller heard during a session as
// audio, so the session can be replayed offline through the whole pipeline
// and marked afterwards (for example at each drop) to score the light.
//
// A recording is two files: song.wav (16-bit mono PCM at the capture sample
// rate, as the analysis sees it) and song.json (the session details and the
// marks). Recordings are copies of the music: keep them to yourself.
package recording

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/utils"
)

// Version is the format version written to the details file.
const Version = 2

// Details describe a recording: the session it comes from and its marks.
type Details struct {
	Version    int       `json:"version"`
	Started    time.Time `json:"started"`
	Device     string    `json:"device,omitempty"`
	SampleRate int       `json:"sample_rate"`
	FrameSize  int       `json:"frame_size"`
	// Gaps is how many blocks of audio the live pipeline dropped; the
	// recording has silence in their place, so its timing stays right.
	Gaps  int    `json:"gaps"`
	Marks []Mark `json:"marks"`
}

// Mark is a moment in the recording, in seconds from its start.
type Mark struct {
	T     float64 `json:"t"`
	Label string  `json:"label"`
}

// Recording is a loaded recording.
type Recording struct {
	Details
	AudioPath   string    // the WAV file
	DetailsPath string    // the JSON file
	Audio       []float64 // mono samples, -1..1
}

// Paths returns the audio and details file of the recording at path, which
// may name either file or neither ("song", "song.wav", "song.json").
func Paths(path string) (audio, details string) {
	base := strings.TrimSuffix(strings.TrimSuffix(path, ".wav"), ".json")
	return base + ".wav", base + ".json"
}

// Recorder writes a recording. It is safe for concurrent use.
type Recorder struct {
	mu          sync.Mutex
	details     Details
	detailsPath string
	file        *os.File
	buf         *bufio.Writer
	samples     int64
	lastBlock   int64     // sequence number of the last block written, -1 before the first
	start       time.Time // when the first block began
	err         error     // the first write error; later writes are skipped
	closed      bool
}

// Create starts a recording at path (see Paths), creating its directory if
// needed. d describes the session; Create fills in the version, start and gaps.
func Create(path string, d Details) (*Recorder, error) {
	audioPath, detailsPath := Paths(path)
	if err := os.MkdirAll(filepath.Dir(audioPath), 0o755); err != nil {
		return nil, eris.Wrap(err, "create recording directory")
	}
	f, err := os.Create(audioPath)
	if err != nil {
		return nil, eris.Wrap(err, "create recording")
	}
	d.Version = Version
	r := &Recorder{details: d, detailsPath: detailsPath, file: f, buf: bufio.NewWriterSize(f, 1<<16), lastBlock: -1}
	if err := writeWAVHeader(r.buf, d.SampleRate, 0); err != nil { // sizes are filled in on Close
		f.Close()
		return nil, eris.Wrap(err, "create recording")
	}
	return r, nil
}

// Audio appends a block of mono samples. seq numbers the blocks as captured;
// blocks missing from the sequence (dropped by the live pipeline) are
// recorded as silence. captured is when the block arrived, at its end.
func (r *Recorder) Audio(mono []float64, seq int64, captured time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.err != nil {
		return
	}
	if r.lastBlock < 0 {
		r.start = captured.Add(-time.Duration(float64(len(mono)) / float64(r.details.SampleRate) * float64(time.Second)))
	} else if missing := seq - r.lastBlock - 1; missing > 0 {
		r.details.Gaps += int(missing)
		r.writeSamples(make([]float64, int(missing)*len(mono)))
	}
	r.lastBlock = seq
	r.writeSamples(mono)
}

func (r *Recorder) writeSamples(mono []float64) {
	var b [2]byte
	for _, v := range mono {
		binary.LittleEndian.PutUint16(b[:], uint16(int16(math.Round(utils.Clamp(v, -1.0, 1.0)*32767))))
		if _, err := r.buf.Write(b[:]); err != nil {
			r.err = eris.Wrap(err, "write recording")
			return
		}
	}
	r.samples += int64(len(mono))
}

// Stats reports the size of the audio so far and how many blocks were
// dropped by the pipeline.
func (r *Recorder) Stats() (bytes int64, gaps int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return 44 + 2*r.samples, r.details.Gaps
}

// Close finishes the audio file and writes the details file. It returns the
// first error the recording ran into, if any.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return r.err
	}
	r.closed = true
	keep := func(err error, msg string) {
		if err != nil && r.err == nil {
			r.err = eris.Wrap(err, msg)
		}
	}
	keep(r.buf.Flush(), "flush recording")
	if r.err == nil {
		_, err := r.file.Seek(0, io.SeekStart)
		keep(err, "finish recording")
		keep(writeWAVHeader(r.file, r.details.SampleRate, r.samples), "finish recording")
	}
	keep(r.file.Close(), "close recording")

	r.details.Started = r.start
	keep(writeDetails(r.detailsPath, r.details), "write recording details")
	return r.err
}

// writeDetails writes the details file; no marks are written as [].
func writeDetails(path string, d Details) error {
	if d.Marks == nil {
		d.Marks = []Mark{}
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// SaveMarks replaces the marks of the recording at path.
func SaveMarks(path string, marks []Mark) error {
	_, detailsPath := Paths(path)
	d, err := loadDetails(detailsPath)
	if err != nil {
		return err
	}
	d.Marks = marks
	return eris.Wrap(writeDetails(detailsPath, d), "save marks")
}

func loadDetails(path string) (Details, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Details{}, eris.Wrap(err, "read recording details")
	}
	var d Details
	if err := json.Unmarshal(data, &d); err != nil {
		return Details{}, eris.Wrapf(err, "%s is not a recording", path)
	}
	if d.Version != Version {
		return Details{}, eris.Errorf("%s: format version %d, need %d (record it again)", path, d.Version, Version)
	}
	return d, nil
}

// Load reads the recording at path (see Paths).
func Load(path string) (Recording, error) {
	audioPath, detailsPath := Paths(path)
	d, err := loadDetails(detailsPath)
	if err != nil {
		return Recording{}, err
	}
	rec := Recording{Details: d, AudioPath: audioPath, DetailsPath: detailsPath}
	f, err := os.Open(audioPath)
	if err != nil {
		return Recording{}, eris.Wrap(err, "open recording audio")
	}
	defer f.Close()
	var size int64
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	if rec.Audio, err = readWAV(f, d.SampleRate, size); err != nil {
		return Recording{}, eris.Wrapf(err, "read %s", audioPath)
	}
	return rec, nil
}
