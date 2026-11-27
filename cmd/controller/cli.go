package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/cybre/yeelight-music-sync/internal/tuning"
)

type runtimeOptions struct {
	bulbAddr    string
	deviceIndex int
	sampleRate  float64
	frameSize   int
	channels    int
	latency     time.Duration
	visualize   bool
	debug       bool
	record      string
	tuningPath  string
	overrides   map[string]float64 // settings given as flags (--softness, ...), by tuning.Param key
	tuned       tuning.Settings    // resolved from the two above in main
}

// settings returns the tuning to run with: the --tuning file (or the
// defaults), with any setting given as a flag overriding it.
func (o runtimeOptions) settings() (tuning.Settings, error) {
	s := tuning.Default()
	if o.tuningPath != "" {
		var err error
		if s, err = tuning.Load(o.tuningPath); err != nil {
			return s, err
		}
	}
	s, err := s.With(o.overrides)
	if err != nil {
		return s, err
	}
	return s, s.Validate()
}

func parseCLIFlags() runtimeOptions {
	cfg, err := parseFlags(flag.CommandLine, os.Args[1:])
	if err != nil {
		os.Exit(2) // the flag set has said what is wrong
	}
	return cfg
}

// parseFlags reads the options from args, using fs.
func parseFlags(fs *flag.FlagSet, args []string) (runtimeOptions, error) {
	cfg := runtimeOptions{overrides: map[string]float64{}}
	var latencyMs int

	fs.StringVar(&cfg.bulbAddr, "bulb", "", "yeelight bulb address (ip[:port], default port 55443), or on Linux its hardware address (aa:bb:cc:dd:ee:ff) to find it wherever the router puts it")
	fs.IntVar(&cfg.deviceIndex, "device", -1, "audio input device index (leave blank to choose interactively)")
	fs.Float64Var(&cfg.sampleRate, "sample-rate", 0, "capture sample rate (0 = device default)")
	fs.IntVar(&cfg.frameSize, "frame-size", 1024, "analysis frame size in samples")
	fs.IntVar(&cfg.channels, "channels", 2, "number of input channels to capture (<= device max)")
	fs.IntVar(&latencyMs, "latency-ms", 0, "override input latency in milliseconds (0 = device default)")
	fs.StringVar(&cfg.record, "record", "",
		"record what the audio input hears to this file (song -> song.wav + song.json) for cmd/replay, instead of driving the light")
	fs.StringVar(&cfg.tuningPath, "tuning", "",
		"load tuned settings from this file (saved by the replay workbench); a setting given as a flag overrides it")
	fs.BoolVar(&cfg.debug, "debug", false, "enable debug logging")
	fs.BoolVar(&cfg.visualize, "visualize", false, "render realtime ASCII visualization (logs go to stderr)")

	// One flag per setting the workbench tunes, described as it is there.
	defaults := tuning.Default().Values()
	for _, p := range tuning.Params {
		usage := fmt.Sprintf("%s. %s From %v to %v; default %v.", p.Label, p.Help, p.Min, p.Max, defaults[p.Key])
		fs.Func(p.Flag(), usage, func(value string) error {
			v, err := strconv.ParseFloat(value, 64)
			cfg.overrides[p.Key] = v
			return err
		})
	}

	err := fs.Parse(args)
	cfg.latency = time.Duration(latencyMs) * time.Millisecond
	return cfg, err
}
