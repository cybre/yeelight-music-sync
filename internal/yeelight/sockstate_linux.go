package yeelight

import (
	"time"

	"golang.org/x/sys/unix"
)

// sockStateOf asks the kernel about the TCP socket fd.
func sockStateOf(fd int) (sockState, bool) {
	// The bytes still in the send queue: unsent and unacknowledged.
	queued, err := unix.IoctlGetInt(fd, unix.TIOCOUTQ)
	if err != nil {
		return sockState{}, false
	}
	state := sockState{queued: queued}
	// Kernels before 5.4 leave the peer's window at zero: unknown.
	if info, err := unix.GetsockoptTCPInfo(fd, unix.IPPROTO_TCP, unix.TCP_INFO); err == nil {
		state.window = int(info.Snd_wnd)
		state.rtt = time.Duration(info.Rtt) * time.Microsecond
	}
	return state, true
}
