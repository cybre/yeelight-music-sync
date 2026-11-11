package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gordonklaus/portaudio"
	"github.com/rotisserie/eris"
	"golang.org/x/sync/errgroup"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/dsp"
	"github.com/cybre/yeelight-music-sync/internal/patterns"
	"github.com/cybre/yeelight-music-sync/internal/strip"
	"github.com/cybre/yeelight-music-sync/internal/ui"
	"github.com/cybre/yeelight-music-sync/internal/utils"
	"github.com/cybre/yeelight-music-sync/internal/yeelight"
)

type loopConfig struct {
	Bulb       *yeelight.Bulb
	Device     *portaudio.DeviceInfo
	SampleRate float64
	FrameSize  int
	Channels   int
	Latency    time.Duration
	Visualize  bool
	Light      controller.Options
	Analyzer   patterns.Options
}

func main() {
	cfg := parseCLIFlags()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	tuned, err := cfg.settings()
	if err != nil {
		fmt.Fprintln(os.Stderr, utils.ErrString(err))
		os.Exit(1)
	}
	cfg.tuned = tuned

	run := runController
	if cfg.record != "" {
		run = runRecording
	}
	if err := run(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, utils.ErrString(err))
		os.Exit(1)
	}
}

func runController(ctx context.Context, cfg runtimeOptions) error {
	logger := setupLogger(cfg.debug, cfg.visualize)

	bulbs, err := strip.Resolve(ctx, cfg.bulbAddr)
	if err != nil {
		return err
	}

	if err := portaudio.Initialize(); err != nil {
		return eris.Wrap(err, "initialize PortAudio")
	}
	defer portaudio.Terminate()

	bulb, device, err := selectBulbAndDevice(bulbs, cfg)
	if err != nil {
		return eris.Wrap(err, "select bulb/device")
	}

	loopCfg := buildLoopConfig(bulb, device, cfg)

	if cfg.channels > 0 && cfg.channels > int(device.MaxInputChannels) {
		logger.Warn("requested channels exceed device capabilities",
			slog.Int("requested", cfg.channels),
			slog.Int("max", int(device.MaxInputChannels)),
			slog.Int("using", loopCfg.Channels),
		)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var viz *ui.Visualizer
	if loopCfg.Visualize {
		viz = ui.NewVisualizer(cancel)
		defer viz.Close()
	}
	ledCtrl := controller.NewLEDController(logger, viz, loopCfg.Light)

	// The music is followed for as long as the controller runs, and the
	// colours go to the light whenever it is connected: when the strip drops
	// off Wi-Fi and comes back, the tempo, phrase and section carry on from
	// where the song is, not from scratch.
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		if viz != nil {
			defer viz.Close() // the terminal is back before the light's shutdown is logged
		}
		return followMusic(gctx, logger, ledCtrl, loopCfg)
	})
	g.Go(func() error {
		err := strip.Run(gctx, logger, loopCfg.Bulb, ledCtrl, func(ctx context.Context, music *yeelight.MusicModeBulb) error {
			return streamToLight(ctx, logger, ledCtrl, loopCfg.Bulb, music)
		})
		if err == nil {
			cancel() // done with the light: nothing left to follow the music for
		}
		return err // an error stops the group, and is the one reported
	})
	if err := g.Wait(); err != nil && !eris.Is(err, context.Canceled) {
		logger.Error("audio reactive loop failed", utils.ErrAttr(err))
		return err
	}

	return nil
}

func setupLogger(debug, visualize bool) *slog.Logger {
	logOutput := os.Stdout
	logLevel := slog.LevelInfo
	if debug {
		logLevel = slog.LevelDebug
	}
	if visualize && !debug {
		logLevel = slog.LevelWarn
	}
	if visualize {
		logOutput = os.Stderr
	}

	logger := slog.New(slog.NewTextHandler(logOutput, &slog.HandlerOptions{Level: logLevel}))
	slog.SetDefault(logger)

	return logger
}

// streamToLight sends the controller's colours over one music-mode
// connection, until ctx ends or the light is lost.
func streamToLight(ctx context.Context, logger *slog.Logger, ledCtrl *controller.LEDController, bulb *yeelight.Bulb, music *yeelight.MusicModeBulb) error {
	g, gctx := errgroup.WithContext(ctx)
	// In the group, so it has stopped (no query in flight) before the caller
	// may disconnect the bulb.
	g.Go(func() error {
		strip.MonitorHealth(gctx, logger, bulb, ledCtrl.SetBackoff)
		return nil
	})
	g.Go(func() error {
		return ledCtrl.Stream(gctx, music)
	})
	return g.Wait()
}

// followMusic captures audio and analyses it, handing what the music is
// doing to ledCtrl, until ctx ends or capture fails.
func followMusic(ctx context.Context, logger *slog.Logger, ledCtrl *controller.LEDController, cfg loopConfig) error {
	// Short queues: if a stage falls behind, old audio is dropped rather than
	// queued, so the light never lags behind the music.
	frameCh := make(chan audioFrame, frameQueue)
	featuresCh := make(chan dsp.Features, 2)
	analyzer := dsp.NewAnalyzer(cfg.SampleRate, cfg.FrameSize)
	patternAnalyzer := patterns.NewAnalyzer(cfg.Analyzer)

	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		defer close(frameCh)
		return captureAudio(gctx, logger, frameCh, cfg)
	})

	g.Go(func() error {
		defer close(featuresCh)
		var mono []float64
		for {
			select {
			case <-gctx.Done():
				return gctx.Err()
			case frame, ok := <-frameCh:
				if !ok {
					return nil
				}
				mono = dsp.ToMono(frame.samples, cfg.Channels, mono)
				features := analyzer.Process(mono, frame.captured)
				select {
				case featuresCh <- features:
				case <-gctx.Done():
					return gctx.Err()
				}
			}
		}
	})

	g.Go(func() error {
		return ledCtrl.Run(gctx, featuresCh, patternAnalyzer)
	})

	return g.Wait()
}

// audioFrame is one block of interleaved samples and the time it arrived.
type audioFrame struct {
	samples  []float32
	captured time.Time
	seq      int64 // numbers the blocks as captured, so drops downstream are known
}

const (
	// frameQueue is how many captured blocks may wait for analysis.
	frameQueue = 4
	// frameBuffers is the number of reusable sample buffers. A buffer can be
	// queued (frameQueue), being analysed (1) or being filled (1); the rest is
	// slack so a buffer is never refilled while still in use.
	frameBuffers = frameQueue + 4
)

func captureAudio(ctx context.Context, logger *slog.Logger, out chan audioFrame, cfg loopConfig) error {
	if cfg.Device == nil {
		return eris.New("audio device is not specified")
	}

	logger.Info("using audio input device",
		slog.String("name", cfg.Device.Name),
		slog.Float64("sample_rate", cfg.SampleRate),
		slog.Int("channels", cfg.Channels),
		slog.Int("frame_size", cfg.FrameSize))

	params := portaudio.StreamParameters{
		Input: portaudio.StreamDeviceParameters{
			Device:   cfg.Device,
			Channels: cfg.Channels,
			Latency:  cfg.Device.DefaultLowInputLatency,
		},
		SampleRate:      cfg.SampleRate,
		FramesPerBuffer: cfg.FrameSize,
	}
	if cfg.Latency > 0 {
		params.Input.Latency = cfg.Latency
	}

	// Buffers are reused round-robin, so the realtime callback does not allocate.
	var (
		buffers [frameBuffers][]float32
		next    int
		seq     int64
		dropped atomic.Int64
	)
	stream, err := portaudio.OpenStream(params, func(in []float32) {
		captured := time.Now()
		buf := buffers[next]
		if cap(buf) < len(in) {
			buf = make([]float32, len(in))
			buffers[next] = buf
		}
		buf = buf[:len(in)]
		copy(buf, in)
		next = (next + 1) % frameBuffers
		// If analysis is behind, drop the oldest block to keep up.
		frame := audioFrame{samples: buf, captured: captured, seq: seq}
		seq++
		if n := utils.SendNewest(out, frame); n > 0 {
			dropped.Add(int64(n))
		}
	})
	if err != nil {
		return eris.Wrap(err, "open audio stream")
	}
	defer stream.Close()

	if err := stream.Start(); err != nil {
		return eris.Wrap(err, "start audio stream")
	}
	defer stream.Stop()

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if n := dropped.Swap(0); n > 0 {
				logger.Warn("audio analysis fell behind; dropped blocks", slog.Int64("count", n))
			}
		}
	}
}
