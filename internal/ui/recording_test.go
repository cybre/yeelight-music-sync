package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
)

func TestRecordingWarnings(t *testing.T) {
	m := &recordingModel{started: time.Now(), width: 100}
	now := time.Now()

	m.observe(RecordingStatus{Level: -20, Peak: -6}, now)
	assert.Empty(t, m.warnings(now), "music at a healthy level")

	m.observe(RecordingStatus{Level: -90, Peak: -80}, now.Add(time.Second))
	assert.Empty(t, m.warnings(now.Add(2*time.Second)), "a short quiet moment is fine")
	assert.Contains(t, strings.Join(m.warnings(now.Add(5*time.Second)), " "), "No signal for 4 s")

	m.observe(RecordingStatus{Level: -3, Peak: 0, Gaps: 2}, now.Add(6*time.Second))
	w := strings.Join(m.warnings(now.Add(6*time.Second)), " ")
	assert.Contains(t, w, "Clipping")
	assert.Contains(t, w, "2 audio blocks dropped")
	assert.NotContains(t, w, "No signal", "the signal is back")
	assert.NotContains(t, strings.Join(m.warnings(now.Add(10*time.Second)), " "), "Clipping", "the clipping warning fades")
}

func TestPeakHold(t *testing.T) {
	m := &recordingModel{}
	now := time.Now()
	m.observe(RecordingStatus{Level: -20, Peak: -4}, now)
	m.observe(RecordingStatus{Level: -30, Peak: -20}, now.Add(time.Second))
	assert.Equal(t, -4.0, m.peakHeld, "held")
	m.observe(RecordingStatus{Level: -30, Peak: -20}, now.Add(2*time.Second))
	assert.Equal(t, -20.0, m.peakHeld, "released after peakHold")
}

func TestMeterAndHistoryFitTheirWidth(t *testing.T) {
	assert.Equal(t, 30, ansi.StringWidth(renderMeter(-12, -3, 30)))
	assert.Equal(t, 30, ansi.StringWidth(renderMeter(-200, -200, 30)), "silence")
	levels := make([]float64, 500)
	assert.Equal(t, 40, ansi.StringWidth(sparkline(levels, 40)), "only the newest that fit")
	assert.Equal(t, "▁█", sparkline([]float64{-100, 0}, 10))
}

func TestRecordingViewShowsTheEssentials(t *testing.T) {
	m := &recordingModel{path: "recordings/song.wav", started: time.Now(), width: 100}
	m.observe(RecordingStatus{Elapsed: 83*time.Second + 400*time.Millisecond, Level: -18, Peak: -6, Bytes: 8_000_000}, time.Now())
	view := ansi.Strip(m.View())
	for _, want := range []string{"REC", "01:23.4", "recordings/song.wav", "8.0 MB", "-18.0 dBFS", "q / esc"} {
		assert.Contains(t, view, want)
	}
}
