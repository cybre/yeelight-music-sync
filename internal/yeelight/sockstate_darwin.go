package yeelight

import (
	"time"

	"golang.org/x/sys/unix"
)

// sockStateOf asks the kernel about the TCP socket fd.
func sockStateOf(fd int) (sockState, bool) {
	info, err := unix.GetsockoptTCPConnectionInfo(fd, unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	if err != nil {
		return sockState{}, false
	}
	return sockState{
		queued: int(info.Snd_sbbytes),
		window: int(info.Snd_wnd),
		rtt:    time.Duration(info.Srtt) * time.Millisecond,
	}, true
}
