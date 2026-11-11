package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// RecordingStatus is one update of the recording screen.
type RecordingStatus struct {
	Elapsed time.Duration
	Level   float64 // RMS of the latest audio, dBFS
	Peak    float64 // loudest sample of the latest audio, dBFS
	Bytes   int64   // size of the audio file so far
	Gaps    int     // blocks the pipeline dropped (recorded as silence)
}

const (
	meterFloorDB    = -60.0 // the meters' bottom; quieter counts as no signal
	clipDB          = -0.1  // a peak this close to full scale is clipping
	noSignalWarning = 3 * time.Second
	clipWarning     = 2 * time.Second
	peakHold        = 1500 * time.Millisecond
	historyStep     = 100 * time.Millisecond // one history column per step
	recordingFPS    = 20
)

var (
	recDotStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Bold(true)
	recDimDotStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("88")).Bold(true)
	recTimeStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("255")).Bold(true)
	recPathStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("246"))
	recLabelStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Width(9)
	recValueStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	recWarnStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	recMeterOK      = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	recMeterHot     = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	recMeterClip    = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	recMeterEmpty   = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))
	recHistoryStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("75"))
)

// RecordingView is the terminal screen of recording mode: is it recording,
// is there a signal, is it clipping, and how much has been saved.
type RecordingView struct {
	screen
}

// NewRecordingView starts the screen for a recording saved to path. onExit
// runs when the user asks to stop.
func NewRecordingView(path string, onExit func()) *RecordingView {
	v := &RecordingView{}
	v.start("recording view", &recordingModel{path: path, exit: exitHook{fn: onExit}, started: time.Now(), width: 80}, time.Second/recordingFPS)
	return v
}

// Update shows the latest status. Updates come faster than the screen
// redraws; extra ones are dropped.
func (v *RecordingView) Update(s RecordingStatus) { v.send(s) }

type recordingModel struct {
	path    string
	exit    exitHook
	started time.Time
	width   int

	status    RecordingStatus
	peakHeld  float64
	peakAt    time.Time
	clippedAt time.Time
	quietFrom time.Time // when the signal went below the floor; zero while there is signal
	history   []float64 // level per historyStep, newest last
	historyAt time.Time
}

func (m *recordingModel) Init() tea.Cmd { return nil }

func (m *recordingModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
	case RecordingStatus:
		m.observe(msg, time.Now())
	case tea.KeyMsg:
		if msg.Type == tea.KeyCtrlC || msg.String() == "q" || msg.String() == "esc" {
			m.exit.invoke()
			return m, tea.Quit
		}
	}
	return m, nil
}

// observe takes in a status update at now.
func (m *recordingModel) observe(s RecordingStatus, now time.Time) {
	m.status = s
	if s.Peak >= m.peakHeld || now.Sub(m.peakAt) > peakHold {
		m.peakHeld, m.peakAt = s.Peak, now
	}
	if s.Peak >= clipDB {
		m.clippedAt = now
	}
	switch {
	case s.Level > meterFloorDB:
		m.quietFrom = time.Time{}
	case m.quietFrom.IsZero():
		m.quietFrom = now
	}
	if now.Sub(m.historyAt) >= historyStep {
		m.history = append(m.history, s.Level)
		if max := 600; len(m.history) > max { // a minute of history at most
			m.history = m.history[len(m.history)-max:]
		}
		m.historyAt = now
	}
}

// warnings lists what needs attention at now.
func (m *recordingModel) warnings(now time.Time) []string {
	var w []string
	if !m.quietFrom.IsZero() && now.Sub(m.quietFrom) >= noSignalWarning {
		w = append(w, fmt.Sprintf("No signal for %.0f s: is the music playing through the selected input?", now.Sub(m.quietFrom).Seconds()))
	}
	if !m.clippedAt.IsZero() && now.Sub(m.clippedAt) < clipWarning {
		w = append(w, "Clipping: turn the system volume down a little")
	}
	if m.status.Gaps > 0 {
		w = append(w, fmt.Sprintf("%d audio blocks dropped (recorded as silence)", m.status.Gaps))
	}
	return w
}

func (m *recordingModel) View() string {
	now := time.Now()
	dot := recDotStyle.Render("●")
	if now.Sub(m.started)%time.Second > 600*time.Millisecond {
		dot = recDimDotStyle.Render("●")
	}
	header := lipgloss.JoinHorizontal(lipgloss.Left,
		dot, " ", recDotStyle.Render("REC"), "  ",
		recTimeStyle.Render(formatElapsed(m.status.Elapsed)), "   ",
		recPathStyle.Render(fmt.Sprintf("%s · %.1f MB", m.path, float64(m.status.Bytes)/1e6)))

	barWidth := max(16, min(m.width-34, 64))
	level := lipgloss.JoinHorizontal(lipgloss.Left,
		recLabelStyle.Render("Level"), renderMeter(m.status.Level, m.peakHeld, barWidth),
		recValueStyle.Render(fmt.Sprintf("  %s dBFS", formatDB(m.status.Level))))
	peak := lipgloss.JoinHorizontal(lipgloss.Left,
		recLabelStyle.Render("Peak"), recValueStyle.Render(formatDB(m.peakHeld)+" dBFS"))
	history := lipgloss.JoinHorizontal(lipgloss.Left,
		recLabelStyle.Render("History"), recHistoryStyle.Render(sparkline(m.history, max(16, min(m.width-14, 120)))))

	lines := []string{header, "", level, peak, history, ""}
	for _, w := range m.warnings(now) {
		lines = append(lines, recWarnStyle.Render("⚠ "+w))
	}
	lines = append(lines, vizHintStyle.Render("The light isn't driven while recording. Press q / esc / ctrl+c to stop and save."))
	return vizContainerStyle.Render(lipgloss.JoinVertical(lipgloss.Left, lines...))
}

// renderMeter draws a level bar from meterFloorDB to 0 dBFS, green up to
// -12 dBFS, amber to -3, red above, with a tick at the held peak.
func renderMeter(levelDB, peakDB float64, width int) string {
	pos := func(db float64) int {
		return int(math.Round((math.Max(db, meterFloorDB) - meterFloorDB) / -meterFloorDB * float64(width)))
	}
	filled, peakAt := pos(levelDB), min(pos(peakDB), width-1)
	var b strings.Builder
	for i := range width {
		db := meterFloorDB + float64(i)/float64(width)*-meterFloorDB
		style := recMeterOK
		switch {
		case db >= -3:
			style = recMeterClip
		case db >= -12:
			style = recMeterHot
		}
		switch {
		case i < filled:
			b.WriteString(style.Render("█"))
		case i == peakAt && peakDB > meterFloorDB:
			b.WriteString(style.Render("▏"))
		default:
			b.WriteString(recMeterEmpty.Render("·"))
		}
	}
	return b.String()
}

// sparkline draws the last width levels (dBFS) as block characters.
func sparkline(levels []float64, width int) string {
	const ramp = "▁▂▃▄▅▆▇█"
	steps := []rune(ramp)
	if len(levels) > width {
		levels = levels[len(levels)-width:]
	}
	var b strings.Builder
	for _, l := range levels {
		f := (math.Max(l, meterFloorDB) - meterFloorDB) / -meterFloorDB
		b.WriteRune(steps[int(math.Round(f*float64(len(steps)-1)))])
	}
	return b.String()
}

func formatElapsed(d time.Duration) string {
	return fmt.Sprintf("%02d:%04.1f", int(d.Minutes()), math.Mod(d.Seconds(), 60))
}

func formatDB(db float64) string {
	if db <= meterFloorDB {
		return "  -∞"
	}
	return fmt.Sprintf("%5.1f", db)
}
