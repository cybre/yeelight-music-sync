package main

import (
	"fmt"

	"github.com/gordonklaus/portaudio"
	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/ui"
	"github.com/cybre/yeelight-music-sync/internal/yeelight"
)

// selectBulbAndDevice picks the bulb (none if bulbs is nil: recording needs
// no light) and the audio input: those given by --bulb and --device, the
// rest interactively, or, without a terminal, the first bulb and the
// default input.
func selectBulbAndDevice(bulbs []*yeelight.Bulb, opts runtimeOptions) (*yeelight.Bulb, *portaudio.DeviceInfo, error) {
	devices, err := portaudio.Devices()
	if err != nil {
		return nil, nil, eris.Wrap(err, "enumerate audio devices")
	}
	if len(devices) == 0 {
		return nil, nil, eris.New("no input devices available")
	}
	if opts.deviceIndex >= len(devices) {
		return nil, nil, eris.Errorf("invalid device index %d", opts.deviceIndex)
	}

	needBulb := bulbs != nil && opts.bulbAddr == ""
	needDevice := opts.deviceIndex < 0
	bulbIndex, deviceIndex := 0, opts.deviceIndex
	if needDevice {
		defaultDevice, err := portaudio.DefaultInputDevice()
		if err != nil {
			return nil, nil, eris.Wrap(err, "resolve default audio input device")
		}
		deviceIndex = effectiveInitialDeviceIndex(-1, defaultDevice.Index, len(devices))
	}

	result, err := ui.RunSetup(
		buildBulbOptions(bulbs),
		buildDeviceOptions(devices),
		ui.SetupConfig{
			RequireBulb:   needBulb,
			RequireDevice: needDevice,
			InitialBulb:   bulbIndex,
			InitialDevice: deviceIndex,
		},
	)
	switch {
	case eris.Is(err, ui.ErrNoInteractiveTTY):
		// Keep the initial choices.
	case err != nil:
		return nil, nil, err
	default:
		if needBulb {
			bulbIndex = result.BulbIndex
		}
		if needDevice {
			deviceIndex = result.DeviceIndex
		}
	}

	device := devices[deviceIndex]
	if device.MaxInputChannels < 1 {
		return nil, nil, eris.Errorf("device %s has no input channels; select a loopback/monitor device", device.Name)
	}
	if bulbs == nil {
		return nil, device, nil
	}
	return bulbs[bulbIndex], device, nil
}

func buildBulbOptions(bulbs []*yeelight.Bulb) []ui.Option {
	options := make([]ui.Option, len(bulbs))
	for i, bulb := range bulbs {
		options[i] = ui.Option{
			Label: describeBulb(bulb),
		}
	}
	return options
}

func describeBulb(bulb *yeelight.Bulb) string {
	name := bulb.Name()
	if name == "" {
		name = "Yeelight"
	}
	id := bulb.ID()
	if id == "" {
		id = "n/a"
	}
	model := bulb.Model()
	if model == "" {
		model = "n/a"
	}
	fw := bulb.FirmwareVersion()
	if fw == "" {
		fw = "n/a"
	}

	return fmt.Sprintf("%s [%s] · model:%s · fw:%s · %s",
		name,
		id,
		model,
		fw,
		bulb.Addr(),
	)
}

func buildDeviceOptions(devices []*portaudio.DeviceInfo) []ui.Option {
	options := make([]ui.Option, len(devices))
	for i, dev := range devices {
		options[i] = ui.Option{
			Label: fmt.Sprintf(
				"[%d] %s · %.0fHz · in:%d · latency:%.1fms",
				i,
				dev.Name,
				dev.DefaultSampleRate,
				dev.MaxInputChannels,
				dev.DefaultLowInputLatency.Seconds()*1000,
			),
		}
	}
	return options
}

func effectiveInitialDeviceIndex(requested, fallback, length int) int {
	if length == 0 {
		return 0
	}
	if requested >= 0 && requested < length {
		return requested
	}
	if fallback >= 0 && fallback < length {
		return fallback
	}
	return 0
}

func buildLoopConfig(bulb *yeelight.Bulb, device *portaudio.DeviceInfo, opts runtimeOptions) loopConfig {
	return loopConfig{
		Bulb:       bulb,
		Device:     device,
		SampleRate: effectiveSampleRate(opts.sampleRate, device.DefaultSampleRate),
		FrameSize:  effectiveFrameSize(opts.frameSize),
		Channels:   sanitizeChannelCount(opts.channels, int(device.MaxInputChannels)),
		Latency:    opts.latency,
		Visualize:  opts.visualize,
		Light:      opts.tuned.Light(),
		Analyzer:   opts.tuned.Analyzer(),
	}
}

func sanitizeChannelCount(requested, max int) int {
	if requested <= 0 {
		return 1
	}

	if max > 0 && requested > max {
		return max
	}

	return requested
}

func effectiveSampleRate(requested, deviceDefault float64) float64 {
	if requested > 0 {
		return requested
	}

	if deviceDefault > 0 {
		return deviceDefault
	}

	return 44100
}

func effectiveFrameSize(requested int) int {
	if requested > 0 {
		return requested
	}

	return 1024
}
