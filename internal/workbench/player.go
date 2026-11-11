package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/tuning"
)

// Strip is where the player sends colours: the light, while it is connected.
type Strip interface {
	Send(controller.Colour)
}

// playerTick is how often the player checks for colours that are due.
const playerTick = 5 * time.Millisecond

// player sends a replay's colours to the strip in time with the song as the
// page plays it. The page tells it where playback is (play, seek, and a
// regular sync); between those it follows the wall clock.
type player struct {
	mu      sync.Mutex
	strip   Strip
	frames  []controller.ReplayFrame
	frame   time.Duration // duration of one frame
	origin  time.Time     // when the song's start was (or would have been), offset included
	playing bool
	next    int // next frame to send
}

// SetStrip connects the player to the light, or disconnects it (nil).
func (s *Server) SetStrip(st Strip) {
	s.player.mu.Lock()
	defer s.player.mu.Unlock()
	s.player.strip = st
}

// Run sends colours to the strip while a song plays, until ctx ends.
func (s *Server) Run(ctx context.Context) {
	ticker := time.NewTicker(playerTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.player.step(now)
		}
	}
}

// step sends the newest colour that has become due by now.
func (p *player) step(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.playing || p.strip == nil || p.frame <= 0 {
		return
	}
	// Frame i ends (and was sent, live) at (i+1) frames into the song.
	due := int(now.Sub(p.origin)/p.frame) - 1
	var colour *controller.Colour
	for ; p.next <= due && p.next < len(p.frames); p.next++ {
		if f := p.frames[p.next]; f.Sent {
			colour = &f.Shown
		}
	}
	if colour != nil {
		p.strip.Send(*colour) // only the newest matters: older ones would be replaced anyway
	}
	if p.next >= len(p.frames) {
		p.playing = false
	}
}

// seek sets where playback is: t seconds into the song, now. offset delays
// the light (positive) or brings it forward (negative). It returns the
// frame playback is at.
func (p *player) seek(now time.Time, t float64, offset time.Duration) int {
	p.origin = now.Add(-time.Duration(t * float64(time.Second))).Add(offset)
	return max(0, int(now.Sub(p.origin)/p.frame)-1)
}

// play starts sending frames, each lasting frame, from t, showing at once
// the colour the light had at that moment.
func (p *player) play(now time.Time, frames []controller.ReplayFrame, frame time.Duration, t float64, offset time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frames, p.frame, p.playing = frames, frame, len(frames) > 0
	if !p.playing {
		return
	}
	at := min(p.seek(now, t, offset), len(frames)-1)
	p.next = at + 1
	if p.strip != nil {
		p.strip.Send(frames[at].Shown)
	}
}

func (p *player) pause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.playing = false
}

// sync corrects drift between the page's audio and the wall clock.
func (p *player) sync(now time.Time, t float64, offset time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.playing {
		return
	}
	if at := p.seek(now, t, offset); at+1 < p.next {
		p.next = at + 1 // behind: don't resend, just wait for the right frame
	}
}

type playRequest struct {
	Song     string          `json:"song"`
	T        float64         `json:"t"`
	OffsetMS float64         `json:"offset_ms"`
	Settings tuning.Settings `json:"settings"`
}

func (r playRequest) offset() time.Duration {
	return time.Duration(r.OffsetMS * float64(time.Millisecond))
}

// decodePlay reads a play or sync request, checking what it needs.
func decodePlay(w http.ResponseWriter, r *http.Request) (playRequest, bool) {
	req := playRequest{Settings: tuning.Default()}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return req, false
	}
	if req.T < 0 || req.OffsetMS < -2000 || req.OffsetMS > 2000 {
		http.Error(w, "t must be >= 0 and offset_ms within ±2000", http.StatusBadRequest)
		return req, false
	}
	return req, true
}

func (s *Server) stripPlay(w http.ResponseWriter, r *http.Request) {
	req, ok := decodePlay(w, r)
	if !ok {
		return
	}
	if err := req.Settings.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, found := s.run(req.Song, req.Settings)
	if !found {
		notFound(w)
		return
	}
	s.player.play(time.Now(), result.Frames, result.FrameDuration(), req.T, req.offset())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) stripPause(w http.ResponseWriter, _ *http.Request) {
	s.player.pause()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) stripSync(w http.ResponseWriter, r *http.Request) {
	req, ok := decodePlay(w, r)
	if !ok {
		return
	}
	s.player.sync(time.Now(), req.T, req.offset())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) stripState(w http.ResponseWriter, _ *http.Request) {
	s.player.mu.Lock()
	defer s.player.mu.Unlock()
	writeJSON(w, map[string]bool{"connected": s.player.strip != nil, "playing": s.player.playing})
}
