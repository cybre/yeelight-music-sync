// Command replay runs recordings made with the controller's --record flag
// through the whole pipeline offline, with the code as it is now.
//
// Print how the light did on each recording, scored against its marks:
//
//	go run ./cmd/replay recordings/*.json
//
// Or open the tuning workbench, a local web page to play the songs, mark
// them, and try settings with instant results; with --strip, the light
// shows the replay in time with the song:
//
//	go run ./cmd/replay --serve [--strip] recordings
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cybre/yeelight-music-sync/internal/controller"
	"github.com/cybre/yeelight-music-sync/internal/recording"
	"github.com/cybre/yeelight-music-sync/internal/replay"
	"github.com/cybre/yeelight-music-sync/internal/strip"
	"github.com/cybre/yeelight-music-sync/internal/tuning"
	"github.com/cybre/yeelight-music-sync/internal/utils"
	"github.com/cybre/yeelight-music-sync/internal/workbench"
	"github.com/cybre/yeelight-music-sync/internal/yeelight"
)

func main() {
	var (
		serve      = flag.Bool("serve", false, "open the tuning workbench for the recordings in the given directory")
		addr       = flag.String("addr", "127.0.0.1:8765", "address the workbench listens on")
		tuningPath = flag.String("tuning", "tuning.json", "tuning file to replay with (defaults if missing); the workbench saves to it")
		useStrip   = flag.Bool("strip", false, "with --serve: show the replay on the light while a song plays")
		bulbAddr   = flag.String("bulb", "", "with --strip: the light's address (ip[:port]), or on Linux its hardware address (aa:bb:cc:dd:ee:ff); otherwise the first one discovered")
	)
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintln(out, "usage: replay [--tuning file] recording.json ...")
		fmt.Fprintln(out, "       replay --serve [--strip [--bulb ip]] [--addr host:port] [--tuning file] recordings-dir")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 || (*serve && flag.NArg() != 1) {
		flag.Usage()
		os.Exit(2)
	}

	var err error
	if *serve {
		err = runServer(flag.Arg(0), *addr, *tuningPath, *useStrip, *bulbAddr)
	} else {
		err = runText(flag.Args(), *tuningPath)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, utils.ErrString(err))
		os.Exit(1)
	}
}

func runText(paths []string, tuningPath string) error {
	settings, found, err := tuning.LoadOrDefault(tuningPath)
	if err != nil {
		return err
	}
	if found {
		fmt.Printf("settings from %s\n\n", tuningPath)
	}
	summaries := make([]replay.Summary, len(paths))
	var g errgroup.Group
	g.SetLimit(replay.Workers)
	for i, path := range paths {
		g.Go(func() error {
			rec, err := recording.Load(path)
			if err != nil {
				return err
			}
			summaries[i] = replay.Run(path, rec, replay.Analyze(rec), settings).Summarize()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	replay.WriteText(os.Stdout, summaries)
	return nil
}

// findRetry is how long to wait before looking for the light again.
const findRetry = 5 * time.Second

// runServer serves the workbench. With useStrip, the light at bulbAddr (or
// the first one discovered, if that is empty) shows the replay.
func runServer(dir, addr, tuningPath string, useStrip bool, bulbAddr string) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	wb, err := workbench.New(dir, tuningPath, logger)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go wb.Run(ctx)

	stripDone := make(chan struct{})
	if !useStrip {
		close(stripDone)
	} else {
		go func() {
			defer close(stripDone)
			if err := runStrip(ctx, logger, bulbAddr, wb); err != nil {
				logger.Error("light unavailable; the workbench runs without it", utils.ErrAttr(err))
			}
		}()
	}
	defer func() { <-stripDone }() // let the light turn off before exiting
	srv := &http.Server{Addr: addr, Handler: wb.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	fmt.Printf("Workbench: http://%s (ctrl+c to stop)\n", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// runStrip keeps the light in music mode and connected to the workbench's
// player until ctx ends, reconnecting when it drops off Wi-Fi.
func runStrip(ctx context.Context, logger *slog.Logger, bulbAddr string, wb *workbench.Server) error {
	// Discovery occasionally misses the light: keep looking.
	var bulbs []*yeelight.Bulb
	for {
		var err error
		if bulbs, err = strip.Resolve(ctx, bulbAddr); err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil
		}
		logger.Warn("light not found; trying again", utils.ErrAttr(err), slog.Duration("in", findRetry))
		if !strip.Sleep(ctx, findRetry) {
			return nil
		}
	}
	bulb := bulbs[0]
	if len(bulbs) > 1 {
		logger.Info("several lights found; using the first (choose with --bulb)", slog.String("using", bulb.Addr().String()))
	}
	return strip.Run(ctx, logger, bulb, nil, func(ctx context.Context, music *yeelight.MusicModeBulb) error {
		sender := controller.NewSender(music, logger)
		wb.SetStrip(sender)
		defer wb.SetStrip(nil)
		go strip.MonitorHealth(ctx, logger, bulb, sender.SetBackoff)
		logger.Info("light connected: it follows the song while one plays in the workbench")
		return sender.Run(ctx)
	})
}
