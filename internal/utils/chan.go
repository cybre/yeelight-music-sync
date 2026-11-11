package utils

// SendNewest sends v on ch without ever blocking. If ch is full, it drops the
// oldest queued value to make room, so consumers that fall behind see the
// latest data instead of a backlog. It reports how many values were dropped
// (0 or 1). It assumes ch has a single sender; concurrent receivers are fine.
func SendNewest[T any](ch chan T, v T) (dropped int) {
	select {
	case ch <- v:
		return 0
	default:
	}
	select {
	case <-ch:
		dropped++
	default: // a receiver took a value in the meantime
	}
	select {
	case ch <- v:
	default: // only possible with a second sender; never block the caller
		dropped++
	}
	return dropped
}
