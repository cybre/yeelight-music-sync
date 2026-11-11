//go:build !darwin && !linux

package yeelight

// sockStateOf can't tell on this platform.
func sockStateOf(int) (sockState, bool) { return sockState{}, false }
