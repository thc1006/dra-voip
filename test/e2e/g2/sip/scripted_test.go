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

package sip

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
)

// A test may mute the recordings of its run without changing another's.
func TestScriptedIndependent(t *testing.T) {
	for _, n := range []int{6, 31} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			var muted, r Run
			scripted(&muted, time.Unix(0, 0), n)
			clear(muted.A.WAV)
			clear(muted.B.WAV)
			scripted(&r, time.Unix(0, 0), n)
			for _, ua := range []struct{ hears, says UA }{{r.A, r.B}, {r.B, r.A}} {
				if want := playfile.Reference(playfile.Build(ua.says.Play))[480:]; !slices.Equal(ua.hears.WAV, want) {
					t.Errorf("%d s from %s: the recording is not that of its play file", n, ua.says.Play.UA)
				}
			}
		})
	}
}

func BenchmarkScripted(b *testing.B) {
	for _, n := range []int{6, 31} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for b.Loop() {
				var r Run
				scripted(&r, time.Unix(0, 0), n)
			}
		})
	}
}
