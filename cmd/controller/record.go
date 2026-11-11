package main

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/gordonklaus/portaudio"
	"github.com/rotisserie/eris"
	"golang.org/x/sync/errgroup"

	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/recording"
	"github.com/cybre/yeelight-music-sync/internal/ui"
)

// runRecording records what the audio input hears to cfg.record, for
// replaying offline (see cmd/replay). The light isn't used.
func runRecording(ctx context.Context, cfg runtimeOptions) error {
	logger := setupLogger(cfg.debug, true)

	if err := portaudio.Initialize(); err != nil {
		return eris.Wrap(err, "initialize PortAudio")
	}
	defer portaudio.Terminate()

	_, device, err := selectBulbAndDevice(nil, cfg)
	if err != nil {
		return err
	}
	loopCfg := buildLoopConfig(nil, device, cfg)

	rec, err := recording.Create(cfg.record, recording.Details{
		Device:     device.Name,
		SampleRate: int(loopCfg.SampleRate),
		FrameSize:  loopCfg.FrameSize,
	})
	if err != nil {
		return err
	}
	audioPath, _ := recording.Paths(cfg.record)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	view := ui.NewRecordingView(audioPath, cancel)

	frames := make(chan audioFrame, frameQueue)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		defer close(frames)
		return captureAudio(gctx, logger, frames, loopCfg)
	})
	started := time.Now()
	g.Go(func() error {
		var mono []float64
		for frame := range frames {
			mono = dsp.ToMono(frame.samples, loopCfg.Channels, mono)
			rec.Audio(mono, frame.seq, frame.captured)
			level, peak := levels(mono)
			bytes, gaps := rec.Stats()
			view.Update(ui.RecordingStatus{Elapsed: time.Since(started), Level: level, Peak: peak, Bytes: bytes, Gaps: gaps})
		}
		return nil
	})

	err = g.Wait()
	view.Close()
	if cerr := rec.Close(); cerr != nil {
		return cerr
	}
	if err != nil && !eris.Is(err, context.Canceled) {
		return err
	}
	bytes, gaps := rec.Stats()
	fmt.Printf("Saved %s (%s, %.1f MB", audioPath, time.Since(started).Round(100*time.Millisecond), float64(bytes)/1e6)
	if gaps > 0 {
		fmt.Printf(", %d dropped blocks recorded as silence", gaps)
	}
	fmt.Println(").")
	fmt.Println("Mark and tune it with: go run ./cmd/replay --serve", audioPath)
	return nil
}

// levels returns the RMS and peak of samples in dBFS (-inf for silence).
func levels(samples []float64) (rms, peak float64) {
	for _, v := range samples {
		peak = max(peak, math.Abs(v))
	}
	return 20 * math.Log10(dsp.RootMeanSquare(samples)), 20 * math.Log10(peak)
}
