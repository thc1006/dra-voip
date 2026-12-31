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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// playFiles are the 8 s that each UA sends of its play file, by the UA's letter.
var playFiles = sync.OnceValue(func() map[string][]int16 {
	files := map[string][]int16{}
	for i, name := range []string{"a", "b", "c", "d"} {
		files[name] = playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-" + name, Freq: tone.Frequencies[i],
			Amplitude: g0a.ToneAmplitude, Seconds: 8}))
	}
	return files
})

// spoken is a copy of what UA ua-NAME sends.
func spoken(name string) []int16 { return slices.Clone(playFiles()[name]) }

// sum stands for the SHA-256 of packet i.
func sum(i int) string { return fmt.Sprintf("%064d", i) }

// packetLines are the lines of 400 packets of 20 ms, as in rtp-out.tsv and
// rtp-in.tsv, with a hold of 20 s after the first 100.
var packetLines = sync.OnceValue(func() []string {
	var lines []string
	for i := range 400 {
		sec := 11 + 0.02*float64(i)
		if i >= 100 {
			sec += 20
		}
		lines = append(lines, fmt.Sprintf("%s\t10.77.0.21:4000\t10.77.0.11:20000\t7\t%d\t%d\t0\tfalse\t%s\n", at(sec).Format(time.RFC3339Nano), i, 160*i, sum(i)))
	}
	return lines
})

// packets are the first n of packetLines.
func packets(n int) string { return strings.Join(packetLines()[:n], "") }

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
	t.Parallel()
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
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-callee", "rtp-in.tsv"): strings.Replace(packets(400), sum(9)+"\n", sum(400)+"\n", 1)})
		}},
		{"half of ua-a's recording", "void ua-a in call a has a recording of 32000 samples, and packets of 64000", func(t *testing.T, ua string) {
			writeWAV(t, filepath.Join(ua, "a-caller"), spoken("b")[:32000])
		}},
		{"a recording of nothing", "void ua-a in call a has a recording of 0 samples", func(t *testing.T, ua string) {
			writeWAV(t, filepath.Join(ua, "a-caller"), nil)
		}},
		{"half of ua-a's rtp-in.tsv", "void ua-a in call a has a recording of 64000 samples, and packets of 32000", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-caller", "rtp-in.tsv"): packets(200)})
		}},
		{"half of ua-b's rtp-out.tsv", "void ua-a in call a got packets from after the end of ua-b's rtp-out.tsv", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-callee", "rtp-out.tsv"): packets(200)})
		}},
		{"ua-a hears itself after those halves", "fail ua-a in call a heard a tone of 643 Hz", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-caller", "rtp-in.tsv"): packets(200), filepath.Join(ua, "a-callee", "rtp-out.tsv"): packets(200)})
			writeWAV(t, filepath.Join(ua, "a-caller"), append(spoken("b")[:32000], spoken("a")[32000:]...))
		}},
		{"a packet missing within ua-b's rtp-out.tsv", "fail ua-a in call a got what ua-b did not send", func(t *testing.T, ua string) {
			lines := strings.SplitAfter(packets(400), "\n")
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-callee", "rtp-out.tsv"): strings.Join(append(lines[:200], lines[201:]...), "")})
		}},
		{"a line of ua-b's rtp-out.tsv that cannot be read", "void ua-a in call a: ", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-callee", "rtp-out.tsv"): strings.Replace(packets(400), sum(9)+"\n", sum(9)+"\tx\n", 1)})
		}},
		{"the first line of ua-a's rtp-in.tsv broken", "void ua-a in call a: ", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-caller", "rtp-in.tsv"): "x" + packets(400)})
		}},
		{"the first line of ua-b's rtp-out.tsv broken", "void ua-a in call a: ", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-callee", "rtp-out.tsv"): "x" + packets(400)})
		}},
		{"ua-a's rtp-in.tsv cut in its last field", "void ua-a in call a: ", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "a-caller", "rtp-in.tsv"): strings.TrimSuffix(packets(400), "99\n")})
		}},
		{"call b exited 1", "void the exit status of call b is \"1\", not 0", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "..", "calls", "b", "exit"): "1\n"})
		}},
		{"a call of 1 s", "void ua-a in call c: observation-requirement/coverage", func(t *testing.T, ua string) {
			writeCall(t, filepath.Dir(ua), "c", 50)
		}},
		{"ua-d got no RTP", "void ua-d in call b got no RTP", func(t *testing.T, ua string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(ua, "b-callee", "rtp-in.tsv"): ""})
		}},
		{"no recording of call c", "void ua-a in call c: ", func(t *testing.T, ua string) {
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
	stillFails(t, func() string {
		dir := crosstalkRun(t, threeCalls(), nil)
		writeWAV(t, filepath.Join(dir, "ua", "a-caller"), spoken("a"))
		return dir
	}, func(dir string) (g1.Observation, error) { return Crosstalk(dir, "main") },
		"capture/bridge.pcap", "ua/a-caller/rtp-in.tsv", "ua/a-callee/rtp-out.tsv", "ua/b-callee/recv.wav")
	lackingFiles(t, func() string { return crosstalkRun(t, threeCalls(), nil) }, func(dir string) (g1.Observation, error) { return Crosstalk(dir, "main") },
		"ua/a-caller/rtp-in.tsv", "ua/b-callee/rtp-out.tsv", "ua/c-callee/recv.wav")
}
