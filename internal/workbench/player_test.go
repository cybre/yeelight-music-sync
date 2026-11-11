package workbench

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/tuning"
)

const tick = 20 * time.Millisecond // one frame in these tests

type fakeStrip struct {
	mu   sync.Mutex
	hues []int
}

func (f *fakeStrip) Send(c controller.Colour) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hues = append(f.hues, c.Hue)
}

func (f *fakeStrip) sent() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.hues...)
}

// frames is n frames whose shown colour has hue i; every third one was
// held back by the rate cap.
func frames(n int) []controller.ReplayFrame {
	out := make([]controller.ReplayFrame, n)
	for i := range out {
		out[i] = controller.ReplayFrame{Sent: i%3 != 2, Shown: controller.Colour{Hue: i}}
	}
	return out
}

func TestPlayerSendsColoursAsTheyFallDue(t *testing.T) {
	strip := &fakeStrip{}
	p := &player{strip: strip}
	start := time.Unix(1000, 0)

	p.play(start, frames(100), tick, 0, 0)
	assert.Equal(t, []int{0}, strip.sent(), "the colour at the start, at once")

	p.step(start.Add(3 * tick)) // frames 1 and 2 are due; 2 wasn't sent live
	assert.Equal(t, []int{0, 1}, strip.sent())
	p.step(start.Add(3 * tick))
	assert.Equal(t, []int{0, 1}, strip.sent(), "nothing twice")
	p.step(start.Add(10 * tick)) // frames 3..9: only the newest sent one
	assert.Equal(t, []int{0, 1, 9}, strip.sent())
}

func TestPlayerStartsWhereThePageIs(t *testing.T) {
	strip := &fakeStrip{}
	p := &player{strip: strip}
	start := time.Unix(1000, 0)

	p.play(start, frames(1000), tick, 50*tick.Seconds(), 0)
	assert.Equal(t, []int{49}, strip.sent(), "the colour 50 frames in")
	p.step(start.Add(2 * tick))
	assert.Equal(t, []int{49, 51}, strip.sent(), "frame 50 wasn't sent live")
}

func TestPlayerOffsetDelaysTheLight(t *testing.T) {
	strip := &fakeStrip{}
	p := &player{strip: strip}
	start := time.Unix(1000, 0)

	p.play(start, frames(100), tick, 20*tick.Seconds(), 5*tick)
	assert.Equal(t, []int{14}, strip.sent(), "5 frames behind the audio")
}

func TestPlayerPauseAndSync(t *testing.T) {
	strip := &fakeStrip{}
	p := &player{strip: strip}
	start := time.Unix(1000, 0)
	p.play(start, frames(1000), tick, 0, 0)

	p.pause()
	p.step(start.Add(50 * tick))
	assert.Equal(t, []int{0}, strip.sent(), "nothing while paused")

	p.play(start.Add(50*tick), frames(1000), tick, 0, 0) // resumed from the start
	p.sync(start.Add(51*tick), 30*tick.Seconds(), 0)     // the page jumped ahead to frame 30
	p.step(start.Add(51 * tick))
	assert.Equal(t, []int{0, 0, 28}, strip.sent(), "caught up to the page's position")

	p.sync(start.Add(52*tick), 10*tick.Seconds(), 0) // and back to frame 10
	p.step(start.Add(52 * tick))
	assert.Equal(t, []int{0, 0, 28}, strip.sent(), "nothing resent at the jump")
	p.step(start.Add(53 * tick))
	assert.Equal(t, []int{0, 0, 28, 10}, strip.sent(), "frame 10 when its time comes")
}

func TestPlayerWithoutAStripDoesNothing(t *testing.T) {
	p := &player{}
	start := time.Unix(1000, 0)
	p.play(start, frames(10), tick, 0, 0)
	p.step(start.Add(5 * tick))
}

func TestStripEndpoints(t *testing.T) {
	srv, _, _ := newServer(t)
	state := decode[map[string]bool](t, do(t, "GET", srv.URL+"/api/strip", nil))
	assert.False(t, state["connected"])

	play := playRequest{Song: "kicks", T: 1, Settings: tuning.Default()}
	assert.Equal(t, 204, do(t, "POST", srv.URL+"/api/strip/play", play).StatusCode, "playing without a strip is fine")
	assert.Equal(t, 204, do(t, "POST", srv.URL+"/api/strip/sync", play).StatusCode)
	assert.Equal(t, 204, do(t, "POST", srv.URL+"/api/strip/pause", nil).StatusCode)

	play.Song = "nope"
	assert.Equal(t, 404, do(t, "POST", srv.URL+"/api/strip/play", play).StatusCode)
	play.Song, play.OffsetMS = "kicks", 5000
	assert.Equal(t, 400, do(t, "POST", srv.URL+"/api/strip/play", play).StatusCode)
}
