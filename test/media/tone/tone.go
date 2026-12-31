/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package tone generates the test tones and measures their leakage with a
// one-frequency DFT, the value the Goertzel algorithm computes.
package tone

import (
	"fmt"
	"math"
	"math/cmplx"
)

// Frequencies are tones A to D. Each leaks little into the others' DFT
// sums, and every third-order intermodulation product, folded at 4 kHz, is at
// least 28 Hz from every tone.
var Frequencies = [4]float64{643, 1031, 1523, 1987}

// Window selects the analysis window.
type Window int

const (
	// Rect is no window.
	Rect Window = iota
	// Hann is the periodic Hann window, w[t] = 0.5 - 0.5*cos(2*pi*t/n).
	Hann
)

// Magnitude returns |sum w[t]*x[t]*exp(-j*2*pi*freq*t/sampleRate)|.
func Magnitude(x []float64, freq, sampleRate float64, w Window) float64 {
	return NewMeter(len(x), freq, sampleRate, w).Magnitude(x)
}

// Meter holds the factors of Magnitude for one length, frequency and window.
type Meter struct {
	w []float64
	e []complex128 // exp(-j*2*pi*freq*t/sampleRate)
}

// NewMeter returns the Meter of n samples.
func NewMeter(n int, freq, sampleRate float64, w Window) Meter {
	m := Meter{make([]float64, n), make([]complex128, n)}
	for t := range n {
		m.w[t] = 1
		if w == Hann {
			m.w[t] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(t)/float64(n))
		}
		m.e[t] = cmplx.Exp(complex(0, -2*math.Pi*freq*float64(t)/sampleRate))
	}
	return m
}

// Magnitude is the function Magnitude of x, which has m's n samples.
func (m Meter) Magnitude(x []float64) float64 {
	if len(x) != len(m.w) {
		panic(fmt.Sprintf("tone: %d samples for a meter of %d", len(x), len(m.w)))
	}
	var sum complex128
	for t, v := range x {
		sum += complex(m.w[t]*v, 0) * m.e[t]
	}
	return cmplx.Abs(sum)
}

// Sample returns amplitude*sin(2*pi*freq*t/sampleRate + phase), rounded half to even
// and clamped to the int16 range.
func Sample(freq, amplitude, phase, sampleRate float64, t int) int16 {
	v := math.RoundToEven(amplitude * math.Sin(2*math.Pi*freq*float64(t)/sampleRate+phase))
	return int16(min(max(v, math.MinInt16), math.MaxInt16))
}

// Sine returns the first n samples of the tone that Sample gives.
func Sine(freq, amplitude, phase, sampleRate float64, n int) []int16 {
	out := make([]int16, n)
	for t := range out {
		out[t] = Sample(freq, amplitude, phase, sampleRate, t)
	}
	return out
}
