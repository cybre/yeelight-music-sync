package yeelight

import (
	"net"
	"time"
)

// sockState is what the operating system knows about the sending side of a
// TCP connection.
type sockState struct {
	queued int           // bytes written but not yet acknowledged by the peer
	window int           // bytes the peer last said it could still take; 0 if unknown
	rtt    time.Duration // smoothed round-trip time; 0 if unknown
}

// readSockState reports the state of conn's sending side. ok is false if the
// operating system can't tell.
func readSockState(conn net.Conn) (state sockState, ok bool) {
	tcp, isTCP := conn.(*net.TCPConn)
	if !isTCP {
		return state, false
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return state, false
	}
	err = raw.Control(func(fd uintptr) { state, ok = sockStateOf(int(fd)) })
	return state, ok && err == nil
}
