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

package x04

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// spoken is the 8 s of its play file that UA ua-NAME sends.
func spoken(name string) []int16 {
	return playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-" + name, Freq: tone.Frequencies[strings.Index("abcd", name)],
		Amplitude: g0a.ToneAmplitude, Seconds: 8}))
}

// packets are the lines of n packets of 20 ms, as in rtp-out.tsv and
// rtp-in.tsv, with a hold of 20 s after the first 100.
func packets(n int) string {
	var b strings.Builder
	for i := range n {
		sec := 11 + 0.02*float64(i)
		if i >= 100 {
			sec += 20
		}
		fmt.Fprintf(&b, "%s\t10.77.0.21:4000\t10.77.0.11:20000\t7\t%d\t%d\t0\tfalse\tsum%d\n", at(sec).Format(time.RFC3339Nano), i, 160*i, i)
	}
	return b.String()
}

// callUAs are the letters of each call's caller and callee.
var callUAs = map[string]string{"a": "ab", "b": "cd", "c": "ab"}

// writeCall writes what the UAs of call recorded of n packets each way.
func writeCall(t *testing.T, dir, call string, n int) {
	t.Helper()
	for i, name := range []string{"caller", "callee"} {
		d := filepath.Join(dir, "ua", call+"-"+name)
		labfake.WriteFiles(t, map[string]string{filepath.Join(d, "rtp-in.tsv"): packets(n), filepath.Join(d, "rtp-out.tsv"): packets(n)})
		writeWAV(t, d, spoken(callUAs[call][1-i : 2-i])[:160*n])
	}
}

func writeWAV(t *testing.T, dir string, pcm []int16) {
	t.Helper()
	if err := wav.Write(filepath.Join(dir, "recv.wav"), 8000, pcm); err != nil {
		t.Fatal(err)
	}
}

func TestCrosstalkTones(t *testing.T) {
	mixed := spoken("d")
	for i, v := range spoken("b") {
		mixed[i] += v / 8
	}
	for _, tc := range []struct {
		name, want string
		change     func(t *testing.T, ua string)
	}{
		{"ua-a hears itself in call a", "fail ua-a in call a heard a tone of 643 Hz, which is not ua-b's", func(t *testing.T, ua string) {
			writeWAV(t, filepath.Join(ua, "a-caller"), spoken("a"))
		}},
		{"ua-c hears call a behind ua-d", "fail ua-c in call b heard a tone of 1031 Hz, which is not ua-d's", func(t *testing.T, ua string) {
			writeWAV(t, filepath.Join(ua, "b-caller"), mixed)
		}},
		// Whether a UA hears its peer is another judgment.
		{"ua-b hears nothing in call c", "holds", func(t *testing.T, ua string) {
			writeWAV(t, filepath.Join(ua, "c-callee"), make([]int16, 8*8000))
		}},
		{"a packet that ua-a did not send", "fail ua-b in call a got what ua-a did not send", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-callee", "rtp-in.tsv"): strings.Replace(packets(400), "sum9\n", "other\n", 1)})
		}},
		{"a call of 1 s", "void ua-a in call c: observation-requirement/coverage", func(t *testing.T, ua string) {
			writeCall(t, filepath.Dir(ua), "c", 50)
		}},
		{"ua-d got no RTP", "void ua-d in call b got no RTP", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "b-callee", "rtp-in.tsv"): ""})
		}},
		{"no recording of call c", "void call c's recordings: ", func(t *testing.T, ua string) {
			if err := os.RemoveAll(filepath.Join(ua, "c-caller")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := crosstalkRun(t, threeCalls(), nil)
			tc.change(t, filepath.Join(dir, "ua"))
			if o, err := Crosstalk(dir, "main"); err != nil || !first(o, "x04-crosstalk", tc.want) {
				t.Errorf("Crosstalk() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	lackingFiles(t, func() string { return crosstalkRun(t, threeCalls(), nil) }, func(dir string) (g1.Observation, error) { return Crosstalk(dir, "main") },
		"ua/a-caller/rtp-in.tsv", "ua/b-callee/rtp-out.tsv", "ua/c-callee/recv.wav")
}
