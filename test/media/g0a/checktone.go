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
	"fmt"

	"github.com/thc1006/dra-voip/test/media/tone"
)

// CheckTone looks at the middle second of a recording for the peer's tone,
// want, and against the recorder's own, other. want must reach a tenth of
// the magnitude a tone at the run's amplitude would have, so silence
// fails, and other must stay at or under a hundredth of want. These are
// smoke bounds, not calibrated ones. The peer's time markers alone raise
// other to as much as 0.0057 of want in a 20 s call and 0.0092 in calls of
// up to 30 minutes. A jitter buffer adjustment inside the second can fail
// the check, and in calls longer than M01's 20 s, so can one concealed
// packet.
func CheckTone(samples []int16, want, other float64, amplitude int) error {
	if len(samples) < sampleRate {
		return fmt.Errorf("%d samples, less than a second", len(samples))
	}
	x := make([]float64, sampleRate)
	mid := len(samples)/2 - sampleRate/2
	for i := range x {
		x[i] = float64(samples[mid+i])
	}
	own := tone.Magnitude(x, want, sampleRate, tone.Rect)
	leak := tone.Magnitude(x, other, sampleRate, tone.Rect)
	floor := float64(amplitude) * sampleRate / 2 / 10
	// Written so that NaN fails too.
	if !(own >= floor) {
		return fmt.Errorf("%g Hz magnitude %.3g, under the floor %.3g", want, own, floor)
	}
	if !(leak*100 <= own) {
		return fmt.Errorf("%g Hz magnitude %.3g is over a hundredth of %g Hz's %.3g", other, leak, want, own)
	}
	return nil
}
