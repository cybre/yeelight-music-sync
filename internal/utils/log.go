package utils

import (
	"log/slog"

	"github.com/rotisserie/eris"
)

// ErrAttr logs err as its message chain ("send set_power: no response
// within 3s"), without the stack trace eris attaches, which turns every
// warning into a dozen lines.
func ErrAttr(err error) slog.Attr {
	return slog.String("error", ErrString(err))
}

// ErrString is err's message chain without a stack trace.
func ErrString(err error) string {
	if err == nil {
		return ""
	}
	return eris.ToString(err, false)
}
