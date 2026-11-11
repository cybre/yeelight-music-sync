package ui

import (
	"log/slog"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// screenCloseTimeout bounds how long Close waits for the terminal to be
// restored, so a stuck UI can't hang shutdown.
const screenCloseTimeout = 2 * time.Second

// screen is a full-screen terminal program that is sent updates, which may
// come faster than it redraws.
type screen struct {
	program   *tea.Program
	interval  time.Duration // the least time between updates passed on
	mu        sync.Mutex
	lastSend  time.Time
	closeOnce sync.Once
	done      chan struct{} // closed when the program has exited and restored the terminal
}

// start runs model full-screen, passing on an update every interval at most.
// name is what the log calls the screen.
func (s *screen) start(name string, model tea.Model, interval time.Duration) {
	s.program = tea.NewProgram(model, tea.WithAltScreen(), tea.WithoutSignalHandler())
	s.interval = interval
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		if _, err := s.program.Run(); err != nil {
			slog.Warn(name+" stopped", slog.Any("error", err))
		}
	}()
}

// send passes msg on to the program, or drops it if the last one was passed
// on less than interval ago.
func (s *screen) send(msg tea.Msg) {
	s.mu.Lock()
	if time.Since(s.lastSend) < s.interval {
		s.mu.Unlock()
		return
	}
	s.lastSend = time.Now()
	s.mu.Unlock()
	s.program.Send(msg)
}

// Close stops the screen and waits (briefly) until it has left the alternate
// screen and restored the terminal, so later output (shutdown logs) is
// visible.
func (s *screen) Close() {
	s.closeOnce.Do(func() {
		s.program.Quit()
		select {
		case <-s.done:
		case <-time.After(screenCloseTimeout):
		}
	})
}

// exitHook is what a screen runs, once, when the user asks to leave it.
type exitHook struct {
	fn   func() // may be nil
	once sync.Once
}

func (e *exitHook) invoke() {
	e.once.Do(func() {
		if e.fn != nil {
			e.fn()
		}
	})
}
