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
	"testing"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

func sine(f, amp float64, n int) []int16 { return tone.Sine(f, amp, 0, 8000, n) }

func TestToneOK(t *testing.T) {
	if err := CheckTone(sine(643, ToneAmplitude, 3*8000), 643, 1031); err != nil {
		t.Error(err)
	}
}

func toneFails(t *testing.T, s []int16) {
	t.Helper()
	if err := CheckTone(s, 643, 1031); err == nil {
		t.Error("CheckTone passed")
	}
}

func TestToneAllZero(t *testing.T) { toneFails(t, make([]int16, 3*8000)) }

func TestToneWrong(t *testing.T) { toneFails(t, sine(1031, ToneAmplitude, 3*8000)) }

func TestToneBoth(t *testing.T) {
	s := sine(643, ToneAmplitude/2, 3*8000)
	for i, v := range sine(1031, ToneAmplitude/2, 3*8000) {
		s[i] += v
	}
	toneFails(t, s)
}

// TestToneQuiet: about 7% of the ideal magnitude, under the 10% floor.
func TestToneQuiet(t *testing.T) { toneFails(t, sine(643, 600, 3*8000)) }

func TestToneShort(t *testing.T) { toneFails(t, sine(643, ToneAmplitude, 4000)) }

func TestToneCheckWithMarkers(t *testing.T) {
	// What ua-b receives from ua-a: tone A with its markers, after mu-law.
	s := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: ToneAmplitude, Seconds: 3}))
	if err := CheckTone(s, 643, 1031); err != nil {
		t.Error(err)
	}
}
