package dsp

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRate(t *testing.T) {
	const frame = 1024 * time.Second / 48000
	r := Rate{Window: 2 * time.Second}
	var v float64
	for i := range int(10 * time.Second / frame) {
		v = r.Step(i%12 == 0, frame) // every 256 ms
	}
	assert.InDelta(t, 3.9, v, 0.5)
}
