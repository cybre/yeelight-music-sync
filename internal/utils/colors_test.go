package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHexFromHSV(t *testing.T) {
	assert.Equal(t, "#ff0000", HexFromHSV(0, 1, 1))
	assert.Equal(t, "#00ff00", HexFromHSV(120, 1, 1))
	assert.Equal(t, "#000000", HexFromHSV(200, 1, 0))
	assert.Equal(t, "#0000ff", HexFromHSV(240, 3, 1.5), "saturation and value are clamped")
	assert.Equal(t, "#FFFFFF", HexFromHSV(-1, 1, 1), "not a hue: white")
}
