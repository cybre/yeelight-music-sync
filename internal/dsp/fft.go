package dsp

import (
	"math"
	"math/bits"
)

// fftPlan computes the FFT of real input of one power-of-two length. Its
// tables and output buffer are built once, so run allocates nothing: the
// analyzer transforms two windows per frame.
type fftPlan struct {
	reversed []int        // bit-reversed index of each input sample
	twiddles []complex128 // e^(-2πik/n)
	out      []complex128
}

// newFFTPlan returns a plan for inputs of n samples; n must be a power of
// two, at least 2.
func newFFTPlan(n int) *fftPlan {
	if n < 2 || n&(n-1) != 0 {
		panic("dsp: FFT length must be a power of two")
	}
	p := &fftPlan{reversed: make([]int, n), twiddles: make([]complex128, n), out: make([]complex128, n)}
	shift := bits.UintSize - bits.TrailingZeros(uint(n))
	for i := range p.reversed {
		p.reversed[i] = int(bits.Reverse(uint(i)) >> shift)
		p.twiddles[i] = twiddle(i, n)
	}
	return p
}

// twiddle returns e^(-2πik/n), exact on the axes. The fraction is reduced
// first, so an angle gives the same bits whatever n it is asked for with.
// Working these out another way changes spectra in their last bits, and
// with them the replays of recordings.
func twiddle(k, n int) complex128 {
	if k == 0 {
		return 1
	}
	for k%2 == 0 && n > 4 {
		k, n = k/2, n/2
	}
	if n == 4 {
		return [4]complex128{1, -1i, -1, 1i}[k]
	}
	sin, cos := math.Sincos(-2 * math.Pi * float64(k) / float64(n))
	return complex(cos, sin)
}

// run returns the transform of x, which must hold the plan's number of
// samples. The result is valid until the next run.
func (p *fftPlan) run(x []float64) []complex128 {
	out, n := p.out, len(p.out)
	for i, v := range x {
		out[p.reversed[i]] = complex(v, 0)
	}
	for i := 0; i < n; i += 2 {
		a, b := out[i], out[i+1]
		out[i], out[i+1] = a+b, a-b
	}
	for size := 4; size <= n; size <<= 1 {
		half, stride := size/2, n/size
		for start := 0; start < n; start += size {
			for j := range half {
				a, b := out[start+j], out[start+j+half]*p.twiddles[stride*j]
				out[start+j], out[start+j+half] = a+b, a-b
			}
		}
	}
	return out
}
