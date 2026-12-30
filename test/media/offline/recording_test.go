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

package offline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// uaOut writes ua-b's out directory of a call from t0 to its BYE at 20 s:
// w0 at 0.5 s, the recorder disconnect at disc and a recording of secs
// seconds with polls at 1 to 5 s, three of them anchors before disc.
func uaOut(t *testing.T, secs float64, disc time.Duration) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "ua-b", "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, make([]int16, int(secs*8000))); err != nil {
		t.Fatal(err)
	}
	line := func(d time.Duration, sender, text string) string {
		return fmt.Sprintf("%s %22s  %s\n", t0.Add(d).Format("15:04:05.000"), sender, text)
	}
	log := line(480*time.Millisecond, "stream.c", "Resetting jitter buffer in stream playback start") +
		line(disc, "conf_thread.c", ".Port 5 (sip:ua-a@10.77.10.21) stop transmitting to port 2 (/run/pjsua/rec.wav)")
	var b strings.Builder
	for i, size := range []int{44, 3884, 7724, 11564, 44 + int(secs*16000)} {
		at := t0.Add(time.Duration(i+1) * time.Second).UnixNano()
		fmt.Fprintf(&b, "%d %d %d\n", at, at+1000, size)
	}
	files := map[string]string{"pjsua.log": log, "wavpoll.txt": b.String()}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(out, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRecording(t *testing.T) {
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	b := oracle.Batch{RecordingLengthMs: oracle.Interval{Lo: -4.5, Hi: 2.5}}
	const late = 20500 * time.Millisecond
	for _, tc := range []struct {
		name         string
		secs         float64
		disc         time.Duration
		remove       string
		length, gaps string
	}{
		{"whole", 20, late, "", "holds", "holds"},
		{"1.5 s short", 18.5, late, "", "void sample-tolerance/recording-length: 18.5s long, -1.5s off the log", "holds"},
		// Each batch is written after the disconnect, so none is an anchor.
		{"disconnect before the batches", 1, 900 * time.Millisecond, "", "void sample-tolerance/recording-length", "void derivation/no-anchor"},
		// A missing file is not measured; it gives none of the reasons a
		// file read would give.
		{"no polls", 20, late, "wavpoll.txt", "holds", "void observation-requirement/input: ua-b/out/wavpoll.txt: no such file"},
		{"no log", 20, late, "pjsua.log", "void observation-requirement/input: ua-b/out/pjsua.log: no such file",
			"void observation-requirement/input: ua-b/out/pjsua.log: no such file"},
		{"no recording", 20, late, "rec.wav", "void observation-requirement/input: ua-b/out/rec.wav: no such file", "holds"},
	} {
		dir := uaOut(t, tc.secs, tc.disc)
		if tc.remove != "" {
			if err := os.Remove(filepath.Join(dir, "ua-b", "out", tc.remove)); err != nil {
				t.Fatal(err)
			}
		}
		_, js, _ := recording(dir, d, b, t0.Add(20*time.Second))
		got := make([]string, len(js))
		for i, j := range js {
			got[i] = strings.TrimSpace(string(j.Result) + " " + strings.Join(j.Reasons, "; "))
		}
		if len(js) != 2 || js[0].Kind != judge.RecordingLength || !strings.HasPrefix(got[0], tc.length) ||
			js[1].Kind != judge.WAVAnchors || !strings.HasPrefix(got[1], tc.gaps) {
			t.Errorf("%s: judgments %q, want %s and %s", tc.name, got, tc.length, tc.gaps)
		}
	}
}

// TestRecordingNoBYE dates the log by the last poll when the capture has
// no BYE.
func TestRecordingNoBYE(t *testing.T) {
	m, js, _ := recording(uaOut(t, 18.5, 20500*time.Millisecond), judge.Direction{From: "ua-a", To: "ua-b"},
		oracle.Batch{RecordingLengthMs: oracle.Interval{Lo: -4.5, Hi: 2.5}}, time.Time{})
	if m.LengthMinusDisconnectMs != -1500 || js[0].Result != judge.Void || js[1].Result != judge.Holds {
		t.Errorf("length less the disconnect %v ms, judgments %+v, want -1500 ms, void and holds", m.LengthMinusDisconnectMs, js)
	}
}

// TestRecordingRestart reads a jitter buffer restart from pjsua's log.
func TestRecordingRestart(t *testing.T) {
	dir := uaOut(t, 20, 20500*time.Millisecond)
	at := t0.Add(2 * time.Second).Format("15:04:05.000")
	reset := fmt.Sprintf("%s %22s  Jitter buffer reset\n", at, "strm0x7f697c023bb8")
	appendLog(t, dir, reset+reset)
	_, _, h := recording(dir, judge.Direction{From: "ua-a", To: "ua-b"}, oracle.Batch{}, t0.Add(20*time.Second))
	if len(h.restarts) != 1 || !h.restarts[0].Equal(t0.Add(2*time.Second)) {
		t.Errorf("restarts %v, want one at %v", h.restarts, t0.Add(2*time.Second))
	}
}

// TestRecordingDiscards reads from pjsua's log how many frames the jitter
// buffer discarded.
func TestRecordingDiscards(t *testing.T) {
	dir := uaOut(t, 20, 20500*time.Millisecond)
	appendLog(t, dir, fmt.Sprintf("%s %22s  .JB summary:\n  lost=38 discard=6 empty=31\n", t0.Add(20*time.Second).Format("15:04:05.000"), "stream.c"))
	_, _, h := recording(dir, judge.Direction{From: "ua-a", To: "ua-b"}, oracle.Batch{}, t0.Add(20*time.Second))
	if h.discards != 6 {
		t.Errorf("%d frames discarded, want 6", h.discards)
	}
}

// TestRecordingExtraFrame reads from pjsua's log how long before the
// disconnect the stream of a recording one frame long was destroyed.
func TestRecordingExtraFrame(t *testing.T) {
	const disc = 20480 * time.Millisecond
	for gap, want := range map[time.Duration]judge.Result{2 * time.Millisecond: judge.Holds, 13 * time.Millisecond: judge.Void} {
		dir := uaOut(t, 20, disc)
		appendLog(t, dir, fmt.Sprintf("%s %22s  Stream destroying\n", t0.Add(disc-gap).Format("15:04:05.000"), "stream.c"))
		m, js, _ := recording(dir, judge.Direction{From: "ua-a", To: "ua-b"},
			oracle.Batch{RecordingLengthMs: oracle.Interval{Lo: -3, Hi: 3}}, t0.Add(20*time.Second))
		if m.LengthMinusDisconnectMs != 20 || js[0].Result != want {
			t.Errorf("destroyed %v before the disconnect: %g ms off the log, %+v, want 20 ms and %s", gap, m.LengthMinusDisconnectMs, js[0], want)
		}
	}
}

// appendLog adds text to ua-b's pjsua.log in dir.
func appendLog(t *testing.T, dir, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "ua-b", "out", "pjsua.log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
