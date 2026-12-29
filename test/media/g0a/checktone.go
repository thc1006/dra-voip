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

package g0a

import (
	"errors"
	"fmt"
	"math"
	"math/cmplx"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// ErrFaintOwnTone marks a recording in which CheckTone finds the recorder's
// own tone over its bound but under the floor that it wants of the peer's:
// jitter buffer adjustments alone can do that. ErrOwnTone marks one with the
// own tone at that floor or more, an echo.
var (
	ErrFaintOwnTone = errors.New("faint own tone")
	ErrOwnTone      = errors.New("own tone")
)

// CheckTone looks at the middle second of a recording for the peer's tone,
// want, and against the recorder's own, other. It leaves out the 20 ms
// that fit want worst, where the peer's time marker is, so the tone alone
// raises other to at most 0.0012 of want in a call of any length. want
// must reach a tenth of the magnitude a tone at the run's amplitude would
// have, so silence fails, and other must stay at or under a hundredth of
// want. These are smoke bounds, not calibrated ones; a jitter buffer
// adjustment inside the second can fail the check.
func CheckTone(samples []int16, want, other float64, amplitude int) error {
	x, own, err := middle(samples, want, amplitude)
	if x == nil {
		return err
	}
	leak := tone.Magnitude(x, other, sampleRate, tone.Rect)
	over := fmt.Errorf("%g Hz magnitude %.3g is over a hundredth of %g Hz's %.3g", other, leak, want, own)
	switch {
	case leak >= toneFloor(amplitude):
		return fmt.Errorf("%w: %w", ErrOwnTone, over)
	case err != nil:
		return err
	case leak*100 <= own:
		return nil
	}
	return fmt.Errorf("%w: %w", ErrFaintOwnTone, over)
}

// CheckToneFloor is CheckTone without its bound on the recorder's own tone,
// which a jitter buffer adjustment can break while the peer is heard.
func CheckToneFloor(samples []int16, want float64, amplitude int) error {
	_, _, err := middle(samples, want, amplitude)
	return err
}

// Leak returns the magnitude of the tone other over that of want in s, a
// second of a recording, without the marker, as CheckTone compares the two.
// A want under CheckTone's floor counts as that floor.
func Leak(s []int16, want, other float64) float64 {
	x := withoutMarker(s, want)
	return tone.Magnitude(x, other, sampleRate, tone.Rect) / max(tone.Magnitude(x, want, sampleRate, tone.Rect), toneFloor(ToneAmplitude))
}

// toneFloor is a tenth of the magnitude that a second of a tone at
// amplitude has.
func toneFloor(amplitude int) float64 { return float64(amplitude) * sampleRate / 2 / 10 }

// middle returns the second that CheckTone looks at and want's magnitude
// there, with an error if that is under the floor. A recording under a
// second gives only an error.
func middle(samples []int16, want float64, amplitude int) ([]float64, float64, error) {
	if len(samples) < sampleRate {
		return nil, 0, fmt.Errorf("%d samples, less than a second", len(samples))
	}
	mid := len(samples)/2 - sampleRate/2
	x := withoutMarker(samples[mid:mid+sampleRate], want)
	own := tone.Magnitude(x, want, sampleRate, tone.Rect)
	// Written so that NaN fails too.
	if floor := toneFloor(amplitude); !(own >= floor) {
		return x, own, fmt.Errorf("%g Hz magnitude %.3g, under the floor %.3g", want, own, floor)
	}
	return x, own, nil
}

// CheckToneStart looks at the first 3 s of a recording, 20 ms at a time,
// for the peer's tone, want, against CheckTone's floor scaled to 20 ms.
// At most 5 of the 150 stretches may fall under it. Media the relay sends
// to an address it has not learned, such as the inside address of a UA
// behind a NAT, leaves the start quiet. A smoke bound, as CheckTone's.
func CheckToneStart(samples []int16, want float64, amplitude int) error {
	const frame, frames, quietMax = sampleRate / 50, 150, 5
	if len(samples) < frame*frames {
		return fmt.Errorf("%d samples, less than 3 s", len(samples))
	}
	floor := float64(amplitude) * frame / 2 / 10
	quiet := 0
	x := make([]float64, frame)
	for i := range frames {
		for j, v := range samples[i*frame : (i+1)*frame] {
			x[j] = float64(v)
		}
		if !(tone.Magnitude(x, want, sampleRate, tone.Rect) >= floor) {
			quiet++
		}
	}
	if quiet > quietMax {
		return fmt.Errorf("%g Hz under the floor in %d of the first %d stretches of 20 ms", want, quiet, frames)
	}
	return nil
}

// withoutMarker returns the second s without the MarkerSamples that differ
// most from the fit of want. The tone has whole cycles in a second, so the
// span may wrap around, and the rest stays one stretch of tone.
func withoutMarker(s []int16, want float64) []float64 {
	n, m := len(s), playfile.MarkerSamples
	turn := func(k int) complex128 { return cmplx.Exp(complex(0, 2*math.Pi*want*float64(k)/sampleRate)) }
	var c complex128
	for k, v := range s {
		c += complex(float64(v), 0) / turn(k)
	}
	c *= complex(2/float64(n), 0)
	res := make([]float64, n)
	for k, v := range s {
		d := float64(v) - real(c*turn(k))
		res[k] = d * d
	}
	var sum float64
	for k := range m {
		sum += res[k]
	}
	worst, at := sum, 0
	for k := 1; k < n; k++ {
		sum += res[(k+m-1)%n] - res[k-1]
		if sum > worst {
			worst, at = sum, k
		}
	}
	x := make([]float64, 0, n-m)
	for k := at + m; k < at+n; k++ {
		x = append(x, float64(s[k%n]))
	}
	return x
}
