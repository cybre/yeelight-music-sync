package yeelight

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
)

// bulbInfo holds what is known about a light. It is written by discovery, by
// get_prop results and by "props" notifications from the reader goroutine, and
// read from other goroutines, so every mutable field is guarded by mu.
type bulbInfo struct {
	// mac, if set, is the light's hardware address (immutable): it is
	// looked up by it, and addr follows it wherever the router puts it.
	mac net.HardwareAddr

	mu              sync.RWMutex
	addr            netip.AddrPort // invalid until a light known by mac is first found
	id              string
	model           string
	firmwareVersion string
	support         []string // nil means unknown (bulb not discovered via SSDP)
	power           PowerStatus
	name            string
}

// Addr is where the light was last reached (or discovered, or given).
func (bi *bulbInfo) Addr() netip.AddrPort {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	return bi.addr
}

func (bi *bulbInfo) setAddr(addr netip.AddrPort) {
	bi.mu.Lock()
	defer bi.mu.Unlock()
	bi.addr = addr
}

func (bi *bulbInfo) ID() string {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	return bi.id
}

func (bi *bulbInfo) Name() string {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	return bi.name
}

func (bi *bulbInfo) Model() string {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	return bi.model
}

func (bi *bulbInfo) FirmwareVersion() string {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	return bi.firmwareVersion
}

// Support returns the methods the bulb advertised, or nil if unknown.
func (bi *bulbInfo) Support() []string {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	return slices.Clone(bi.support)
}

func (bi *bulbInfo) Power() PowerStatus {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	return bi.power
}

// supports reports whether method is in the advertised support list. known is
// false when the list is unknown, in which case supported is optimistically true.
func (bi *bulbInfo) supports(method string) (supported, known bool) {
	bi.mu.RLock()
	defer bi.mu.RUnlock()
	if bi.support == nil {
		return true, false
	}
	return slices.Contains(bi.support, method), true
}

func (bi *bulbInfo) setPower(p PowerStatus) {
	bi.mu.Lock()
	defer bi.mu.Unlock()
	bi.power = p
}

// setProp applies one property. Discovery headers, get_prop results and
// notifications all use the same names and (per spec) string values. Empty
// values mean "not supported by this device" and are ignored, as are
// properties this package does not track.
func (bi *bulbInfo) setProp(key, value string) {
	if value == "" {
		return
	}

	bi.mu.Lock()
	defer bi.mu.Unlock()

	switch strings.ToLower(key) {
	case "id":
		bi.id = value
	case "model":
		bi.model = value
	case "fw_ver":
		bi.firmwareVersion = value
	case "support":
		bi.support = strings.Fields(value)
	case "power":
		bi.power = PowerStatus(value)
	case "name":
		bi.name = value
	}
}
