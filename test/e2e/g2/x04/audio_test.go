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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// beats are the driver's beats, one a second from second 5 to 300 but for
// those from skip to until.
func beats(skip, until int) string {
	var b strings.Builder
	for s := 5; s <= 300; s++ {
		if s < skip || s >= until {
			fmt.Fprintln(&b, at(float64(s)).UnixNano())
		}
	}
	return b.String()
}

// In crosstalkRun each UA sends from 11 s to 13 s, and after a hold from
// 33 s to 39 s.
func TestAudio(t *testing.T) {
	t.Parallel()
	presence := func(dir string) (g1.Observation, error) { return AudioPresence(dir, "main") }
	callC := func(dir string) (g1.Observation, error) { return CallAudio(dir, "main", "c") }
	run := func(udps []capture.UDP, skip, until int) string {
		return crosstalkRun(t, udps, map[string]string{"heartbeat.txt": beats(skip, until)})
	}
	silence := func(t *testing.T, d string) { writeWAV(t, d, make([]int16, 8*8000)) }
	noRTP := func(t *testing.T, d string) {
		labfake.WriteFiles(t, map[string]string{filepath.Join(d, "rtp-in.tsv"): ""})
	}
	noneToA := slices.DeleteFunc(threeCalls(), func(u capture.UDP) bool { return u.Dst.String() == "10.77.0.21:4100" })
	fromB := append(slices.Clone(noneToA), udp(150, "10.77.0.22:4100", "10.77.0.11:20000"))
	for _, tc := range []struct {
		name, ua    string // whose files change replaces
		change      func(t *testing.T, d string)
		udps        []capture.UDP
		skip, until int
		// want of x04-audio-presence and x04-c-audio
		presence, callC string
	}{
		{"all hear", "a-caller", func(*testing.T, string) {}, threeCalls(), 0, 0, "holds", "holds"},
		{"ua-b hears nothing in call a", "a-callee", silence, threeCalls(), 0, 0, "fail ua-b in call a from ", "holds"},
		{"ua-a hears nothing in call c", "c-caller", silence, threeCalls(), 0, 0, "fail ua-a in call c from ", "fail ua-a in call c from "},
		{"ua-a hears nothing in call c, with a stall", "c-caller", silence, threeCalls(), 34, 41, "void ua-", "void ua-"},
		{"with a stall in the hold", "c-caller", silence, threeCalls(), 15, 25, "fail ua-a in call c", "fail ua-a in call c"},
		{"the relay sent ua-a no RTP in call c", "c-caller", noRTP, fromB, 0, 0,
			"fail the relay sent ua-a no RTP in call c", "fail the relay sent ua-a no RTP in call c"},
		{"ua-b's RTP did not reach the relay either", "c-caller", noRTP, noneToA, 0, 0,
			"void ua-a recorded no RTP in call c", "void ua-a recorded no RTP in call c"},
		{"ua-a recorded no RTP in call c", "c-caller", noRTP, threeCalls(), 0, 0, "void ua-a recorded no RTP in call c", "void ua-a recorded no RTP in call c"},
		{"call c of 3 s", "c-caller", func(t *testing.T, d string) { writeCall(t, filepath.Dir(filepath.Dir(d)), "c", 250) }, threeCalls(), 0, 0,
			"void ua-d did not send for 3s in call b", "void ua-b did not send for 3s in call c"},
		{"call c's UAs ended with 1", "c-caller", func(t *testing.T, d string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(d, "..", "..", "calls", "c", "exit"): "1\n"})
		}, threeCalls(), 0, 0, "void the exit status of call c", "void the exit status of call c"},
		{"call a's UAs ended with 1", "c-caller", func(t *testing.T, d string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(d, "..", "..", "calls", "a", "exit"): "1\n"})
		}, threeCalls(), 0, 0, "void the exit status of call a", "holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := run(tc.udps, tc.skip, tc.until)
			tc.change(t, filepath.Join(dir, "ua", tc.ua))
			if o, err := presence(dir); err != nil || !first(o, "x04-audio-presence", tc.presence) {
				t.Errorf("AudioPresence() = %+v, %v; want %q", o, err, tc.presence)
			}
			if o, err := callC(dir); err != nil || !first(o, "x04-c-audio", tc.callC) {
				t.Errorf("CallAudio() = %+v, %v; want %q", o, err, tc.callC)
			}
		})
	}
	files := []string{"steps.txt", "calls/c/exit", "ua/c-callee/rtp-out.tsv", "ua/c-callee/recv.wav"}
	whole := func() string { return run(threeCalls(), 0, 0) }
	lackingFiles(t, whole, presence, append(files, "ua/a-callee/rtp-in.tsv")...)
	lackingFiles(t, whole, callC, files...)
	// Only the capture tells whether the relay sent any.
	silent := func() string {
		dir := run(fromB, 0, 0)
		noRTP(t, filepath.Join(dir, "ua", "c-caller"))
		return dir
	}
	lackingFiles(t, silent, callC, "capture/bridge.pcap", "capture/bridge.json", "labcap.exit", "claims.json", "watch-relayepochs.json", "endpointownerships.json")
	// A stall excuses what ua-a does not hear, whatever else is missing.
	stalled := func() string {
		dir := run(threeCalls(), 34, 41)
		silence(t, filepath.Join(dir, "ua", "c-caller"))
		return dir
	}
	lackingFiles(t, stalled, callC, "capture/bridge.pcap", "heartbeat.txt", "steps.txt")
	stillFails(t, silent, presence, "steps.txt", "calls/b/exit", "ua/b-callee/recv.wav", "ua/c-callee/rtp-out.tsv")
	stillFails(t, silent, callC, "calls/c/exit", "ua/c-callee/recv.wav")
}

// Call c lasts from 11 s to 41 s without a hold, and the driver stalls
// from 15 s to 22 s.
func TestAudioStall(t *testing.T) {
	t.Parallel()
	line := func(i int, sec float64) string {
		return fmt.Sprintf("%s\t10.77.0.22:4100\t10.77.0.11:20002\t7\t%d\t%d\t0\tfalse\t%s\n", at(sec).Format(time.RFC3339Nano), i, 160*i, sum(i))
	}
	// lines has the packets from from to to come at once at to.
	lines := func(from, to float64) string {
		var b strings.Builder
		for i := range 1500 {
			sec := 11 + 0.02*float64(i)
			if sec > from && sec < to {
				sec = to
			}
			b.WriteString(line(i, sec))
		}
		return b.String()
	}
	onTime := func(ua string) (udps []capture.UDP) {
		for i := range 1500 {
			udps = append(udps, udp(11+0.02*float64(i), "10.77.0.11:20002", ua))
		}
		return udps
	}
	onTimeLog := lines(0, 0)
	// What ua-a and ua-b say; a case mutes a copy.
	var says [2][]int16
	for i := range says {
		says[i] = playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-" + "ab"[i:i+1], Freq: tone.Frequencies[i],
			Amplitude: g0a.ToneAmplitude, Seconds: 30}))
	}
	for _, tc := range []struct {
		name             string
		muteFrom, muteTo int
		heldFrom, heldTo float64
		udps             []capture.UDP
		without          string // the file that is missing
		want, beside     string // the first reason, and what the reasons have
	}{
		{name: "all heard", want: "holds"},
		{name: "silence after the stall", muteFrom: 30, muteTo: 41, want: "fail ua-a in call c from ", beside: "observation-requirement/"},
		{name: "silence in the stall", muteFrom: 16, muteTo: 20, want: "void ua-a in call c from "},
		{name: "silence, no beats", muteFrom: 30, muteTo: 41, without: "heartbeat.txt", want: "void "},
		{name: "packets held after the stall", heldFrom: 30, heldTo: 31, want: "fail ua-a in call c from ", beside: "no packet for"},
		{name: "packets held just before the stall", heldFrom: 13, heldTo: 14, want: "fail ua-a in call c from ", beside: "no packet for"},
		{name: "packets held in the stall", heldFrom: 16, heldTo: 20, want: "void ua-a in call c from ", beside: "no packet for"},
		{name: "packets read late", heldFrom: 30, heldTo: 31, udps: onTime("10.77.0.21:4100"), want: "void ua-a in call c from ", beside: "the relay sent on time"},
		{name: "packets held, the relay sent ua-b on time", heldFrom: 30, heldTo: 31, udps: onTime("10.77.0.22:4100"), want: "fail ua-a in call c from "},
		{name: "packets held, no bridge capture", heldFrom: 30, heldTo: 31, udps: onTime("10.77.0.21:4100"), without: "capture/bridge.pcap",
			want: "fail ua-a in call c from ", beside: "the bridge capture may lack"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := crosstalkRun(t, slices.Concat(threeCalls(), tc.udps), map[string]string{"heartbeat.txt": beats(16, 22)})
			for i, ua := range []string{"c-caller", "c-callee"} {
				d := filepath.Join(dir, "ua", ua)
				in, pcm := onTimeLog, slices.Clone(says[1-i])
				if ua == "c-caller" {
					in = lines(tc.heldFrom, tc.heldTo)
					clear(pcm[max(tc.muteFrom-11, 0)*8000 : max(tc.muteTo-11, 0)*8000])
				}
				labfake.WriteFiles(t, map[string]string{filepath.Join(d, "rtp-in.tsv"): in, filepath.Join(d, "rtp-out.tsv"): onTimeLog})
				writeWAV(t, d, pcm)
			}
			if tc.without != "" {
				if err := os.Remove(filepath.Join(dir, tc.without)); err != nil {
					t.Fatal(err)
				}
			}
			if o, err := CallAudio(dir, "main", "c"); err != nil || !first(o, "x04-c-audio", tc.want) || !strings.Contains(fmt.Sprint(o.Reasons), tc.beside) {
				t.Errorf("CallAudio() = %+v, %v; want %q with %q", o, err, tc.want, tc.beside)
			}
		})
	}
}

// Call b ends a second before call a does, and ua-a hears nothing in call
// a from then on.
func TestAudioPresenceOverlap(t *testing.T) {
	t.Parallel()
	dir := crosstalkRun(t, threeCalls(), map[string]string{"heartbeat.txt": beats(0, 0)})
	writeCall(t, dir, "b", 355)
	pcm := spoken("b")
	clear(pcm[6.2*8000:])
	writeWAV(t, filepath.Join(dir, "ua", "a-caller"), pcm)
	if o, err := AudioPresence(dir, "main"); err != nil || o.Result != "holds" {
		t.Errorf("AudioPresence() = %+v, %v; want holds, as call b was over", o, err)
	}
	if obs, err := JudgeX04(dir, "main"); err != nil || !first(obs[9], "x04-a-audio", "fail ua-a in call a from ") {
		t.Errorf("JudgeX04() = %+v, %v; want x04-a-audio to fail", obs, err)
	}
}

func TestOverlap(t *testing.T) {
	sends := func(from, to float64) side { return side{Out: []sip.Packet{{At: at(from)}, {At: at(to)}}} }
	x, y := [2]side{sends(1, 20), sends(2, 19)}, [2]side{sends(5, 30), sends(6, 29)}
	want := lab.Window{From: at(6), To: at(19)}
	if xy, yx := overlap(x, y), overlap(y, x); xy != want || yx != want {
		t.Errorf("overlap() = %v and %v the other way, want %v", xy, yx, want)
	}
	y[1].Out = nil
	if w := overlap(x, y); w != (lab.Window{}) {
		t.Errorf("overlap() with a UA that sent nothing = %v, want none", w)
	}
}
