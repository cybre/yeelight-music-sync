package controller

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
)

// kickTrack is d of music with a bass kick every 469 ms (128 bpm).
func kickTrack(d time.Duration) []dsp.Features {
	start := time.Unix(0, 0)
	period := time.Minute / 128
	var frames []dsp.Features
	for at := time.Duration(0); at < d; at += frame {
		f := dsp.Features{Timestamp: start.Add(at), FrameDuration: frame, Centroid: 0.55}
		f.Level = [dsp.NumRanges]float64{0.05, 0.3, 0.15, 0.03}
		if phase := at % period; phase < 4*frame {
			f.Level[dsp.Low] = 0.5
			if phase < frame {
				f.Flux[dsp.Low] = 1.5
			}
		}
		frames = append(frames, f)
	}
	return frames
}

func TestReplayFollowsTheMusic(t *testing.T) {
	analyzerOpts := patterns.DefaultOptions()
	analyzerOpts.PhraseBeats = 16
	out := Replay(kickTrack(30*time.Second), analyzerOpts, DefaultOptions())

	beats, changes := 0, 0
	for _, f := range out {
		if f.Music.Beat {
			beats++
		}
		if f.Light.Change {
			changes++
		}
	}
	assert.InDelta(t, 64, beats, 3, "about one beat per kick")
	assert.GreaterOrEqual(t, changes, 3, "a colour for the music starting, then a step at each 16-beat phrase")
	assert.InDelta(t, 128, out[len(out)-1].Music.Tempo, 2)
}

func TestReplayIsDeterministic(t *testing.T) {
	frames := kickTrack(10 * time.Second)
	opts := DefaultOptions()
	assert.Equal(t, Replay(frames, patterns.DefaultOptions(), opts), Replay(frames, patterns.DefaultOptions(), opts))
}

func TestReplayAppliesTheRateCap(t *testing.T) {
	frames := kickTrack(10 * time.Second)
	sent := func(maxRate float64) (all, urgent int) {
		for _, f := range Replay(frames, patterns.DefaultOptions(), func() Options { o := DefaultOptions(); o.MaxRate = maxRate; return o }()) {
			if f.Sent {
				all++
				if f.Light.Accent {
					urgent++
				}
			}
		}
		return all, urgent
	}
	capped, urgent := sent(10)
	uncapped, _ := sent(0)
	assert.Less(t, capped, uncapped)
	assert.LessOrEqual(t, capped-urgent, 10*10+1, "ordinary updates stay under the cap")
	assert.Greater(t, urgent, 20, "beats still go out")
}

func TestReplayShowsTheLastColourSent(t *testing.T) {
	frames := kickTrack(5 * time.Second)
	out := Replay(frames, patterns.DefaultOptions(), func() Options { o := DefaultOptions(); o.MaxRate = 2; return o }())
	require.True(t, out[0].Sent)
	var shown Colour
	for i, f := range out {
		if !f.Sent {
			require.Equal(t, shown, f.Shown, "between colours sent, the light keeps the last one")
			continue
		}
		// What is sent is the frame's colour, give or take the changes too
		// small to be worth a command.
		want := commandFor(f.Light, frames[i].Timestamp).colour()
		require.Less(t, abs((f.Shown.Hue-want.Hue+540)%360-180), hueStep)
		require.Less(t, abs(f.Shown.Saturation-want.Saturation), saturationStep)
		require.Less(t, abs(f.Shown.Brightness-want.Brightness), brightnessStep)
		shown = f.Shown
	}
}

func TestSenderWritesColoursToTheBulb(t *testing.T) {
	sink := &fakeSink{started: make(chan struct{}, 10)}
	s := NewSender(sink, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = s.Run(ctx) }()

	s.Send(Colour{Hue: 120, Saturation: 90, Brightness: 50})
	<-sink.started
	s.Send(Colour{Hue: 240, Saturation: 90, Brightness: 50}) // no rate cap: sent at once
	select {
	case <-sink.started:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("the second colour was held back")
	}
	require.Eventually(t, func() bool { return len(sink.hues()) == 2 }, time.Second, time.Millisecond)
	assert.Equal(t, []uint16{120, 240}, sink.hues())
}
