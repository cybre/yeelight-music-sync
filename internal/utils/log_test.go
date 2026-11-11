package utils

import (
	"context"
	"strings"
	"testing"

	"github.com/rotisserie/eris"
	"github.com/stretchr/testify/assert"
)

func TestErrStringHasNoStackTrace(t *testing.T) {
	err := eris.Wrap(eris.Wrap(context.DeadlineExceeded, "get_prop"), "ping")

	s := ErrString(err)
	assert.Contains(t, s, "ping")
	assert.Contains(t, s, "get_prop")
	assert.Contains(t, s, "context deadline exceeded")
	assert.False(t, strings.Contains(s, "\n"), "one line, no stack trace: %q", s)
	assert.Empty(t, ErrString(nil))
}
