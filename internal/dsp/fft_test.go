package dsp

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dft is the transform by its definition: slow, but plainly right.
func dft(x []float64) []complex128 {
	n := len(x)
	out := make([]complex128, n)
	for k := range out {
		for j, v := range x {
			out[k] += complex(v, 0) * cmplx.Rect(1, -2*math.Pi*float64(j*k%n)/float64(n))
		}
	}
	return out
}

func TestFFTPlanMatchesTheDefinition(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, n := range []int{2, 4, 8, 64, 1024} {
		x := make([]float64, n)
		for i := range x {
			x[i] = rng.Float64()*2 - 1
		}
		want, got := dft(x), newFFTPlan(n).run(x)
		require.Len(t, got, n)
		for k := range want {
			require.InDelta(t, 0, cmplx.Abs(got[k]-want[k]), 1e-9, "n=%d bin %d", n, k)
		}
	}
}

func TestFFTPlanFindsATone(t *testing.T) {
	const n, bin = 64, 5
	x := make([]float64, n)
	for i := range x {
		x[i] = math.Sin(2 * math.Pi * bin * float64(i) / n)
	}
	for k, c := range newFFTPlan(n).run(x) {
		want := 0.0
		if k == bin || k == n-bin {
			want = n / 2
		}
		assert.InDelta(t, want, cmplx.Abs(c), 1e-9, "bin %d", k)
	}
}

func TestFFTPlanDoesNotAllocate(t *testing.T) {
	p, x := newFFTPlan(2048), make([]float64, 2048)
	require.Zero(t, testing.AllocsPerRun(10, func() { p.run(x) }))
}

func TestFFTPlanNeedsAPowerOfTwo(t *testing.T) {
	assert.Panics(t, func() { newFFTPlan(1000) })
}
