package utils

import (
	"fmt"

	"github.com/crazy3lf/colorconv"
)

func RGBToInt(r, g, b uint8) uint {
	return uint(r)*65536 + uint(g)*256 + uint(b)
}

// HexFromHSV returns "#rrggbb" for a hue in degrees and a saturation and
// value of 0..1 (clamped to that). A hue that is no colour gives white.
func HexFromHSV(h, s, v float64) string {
	r, g, b, err := colorconv.HSVToRGB(h, Clamp(s, 0.0, 1.0), Clamp(v, 0.0, 1.0))
	if err != nil {
		return "#FFFFFF"
	}
	return fmt.Sprintf("#%02x%02x%02x", r, g, b)
}
