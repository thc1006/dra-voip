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

package g0b

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// pairLab is a lab whose UA VMs have podman, with the containers left
// there, and the pjsua image of its build.
func pairLab(t *testing.T, left string) (*labFake, Deps) {
	fakeSudo(t, "", 0)
	f := newLabFake(t)
	f.fs, f.outputs = newFSVMs(t), recordedM01
	digest := "sha256:" + strings.Repeat("e", 64)
	f.answer = func(where string, argv []string) (string, error, bool) {
		if where == "" {
			return `[{"ifname":"lab-media","stats64":{"tx":{"dropped":0}}}]`, nil, argv[0] == "ip"
		}
		if len(argv) < 5 || !strings.Contains(argv[2], "podman") {
			return "", nil, false
		}
		switch args := strings.Join(argv[4:], " "); {
		case strings.HasPrefix(args, "ps -a"):
			return left, nil, true
		case strings.HasPrefix(args, "container inspect"):
			return digest, nil, true
		case strings.HasSuffix(args, "/stat"):
			return statLine(7, "pjsua", MediaPriority, 1), nil, true
		case strings.HasPrefix(args, "wait "):
			return "0\n", nil, true
		}
		return "", nil, true
	}
	d := testDeps(t, f)
	d.Topology = g2Topology()
	d.Build.Images = []lab.ImageRef{{Ref: g0a.PjsuaImage, ConfigDigest: digest}}
	return f, d
}

func TestRunPair(t *testing.T) {
	f, d := pairLab(t, "")
	dir := t.TempDir()
	if err := RunPair(t.Context(), d, dir, testRunID, Pair{Call: m01, Hold: 90 * time.Second, VAD: true, Talk: 2 * time.Second}); err != nil {
		t.Fatal(err)
	}
	runs := f.called(" run -d ")
	if len(runs) != 2 || !strings.HasPrefix(runs[0], "ua-2") || !strings.Contains(runs[0], "--duration=100 ") ||
		!strings.HasPrefix(runs[1], "ua-1") || !strings.Contains(runs[1], "--duration=20 ") || strings.Contains(runs[0]+runs[1], "--no-vad") {
		t.Errorf("started %q; want ua-b on ua-2 for 100 s, then ua-a on ua-1 for 20 s, both with VAD", runs)
	}
	if d.Mono() != 90*time.Second || len(f.called("/run/pjsua/stdin")) != 2 || len(f.called(" rm -f ")) != 2 {
		t.Errorf("after %v: quit %q, removed %q; want both UAs after 90s", d.Mono(), f.called("/run/pjsua/stdin"), f.called(" rm -f "))
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		b, err := os.ReadFile(filepath.Join(dir, ua, "in", "tone.wav"))
		if err != nil || !bytes.HasSuffix(b, make([]byte, 8000)) {
			t.Errorf("%s's play file is not silent at its end: %v", ua, err)
		}
		if _, err := os.Stat(filepath.Join(dir, ua, "out", "stdout.log")); err != nil {
			t.Errorf("%s's outputs: %v", ua, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "capture", "tcpdump.exit")); string(b) != "0\n" {
		t.Errorf("the bridge capture's tcpdump.exit = %q, %v", b, err)
	}
}

// The later calls go on until Done, from a caller started once, and end
// with the first call's callee at Hold.
func TestRunPairLater(t *testing.T) {
	for _, tc := range []struct{ done, max, placed int }{{3, 9, 2}, {9, 2, 1}} {
		f, d := pairLab(t, "")
		f.outputs = t.TempDir()
		for _, ua := range []string{"ua-a", "ua-b", "ua-c", "ua-d"} {
			if err := os.CopyFS(filepath.Join(f.outputs, ua, "out"), os.DirFS(filepath.Join(recordedM01, "ua-a", "out"))); err != nil {
				t.Fatal(err)
			}
		}
		asked := 0
		dir := t.TempDir()
		later := &LaterCalls{Call: g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 5 * time.Second}, Max: tc.max,
			Done: func(pcap string) (bool, error) {
				asked++
				if pcap != filepath.Join(dir, "capture", "bridge.pcap") || len(f.called("/run/pjsua/stdin")) != asked-1 {
					t.Errorf("look %d is at %s after %q", asked, pcap, f.called("/run/pjsua/stdin"))
				}
				return asked == tc.done, nil
			}}
		if err := RunPair(t.Context(), d, dir, testRunID, Pair{Call: m01, Hold: 100 * time.Second, Later: later}); err != nil {
			t.Fatal(err)
		}
		if runs := f.called(" run -d "); len(runs) != 4 || !strings.HasPrefix(runs[2], "ua-2") || !strings.HasPrefix(runs[3], "ua-1") {
			t.Errorf("started %q; want ua-d and ua-c after ua-b and ua-a", runs)
		}
		if in := f.called("/run/pjsua/stdin"); len(in) != tc.placed+4 || !strings.Contains(in[0], "sip:ua-d@") {
			t.Errorf("done %d of %d: pjsua's stdin got %q; want %d more calls of ua-d and four quits", tc.done, tc.max, in, tc.placed)
		}
		if d.Mono() != 100*time.Second || len(f.called(" rm -f ")) != 4 {
			t.Errorf("after %v: removed %q; want every UA at 100s", d.Mono(), f.called(" rm -f "))
		}
	}
}

// A pair that is stopped during its hold leaves no UA behind.
func TestRunPairStopped(t *testing.T) {
	f, d := pairLab(t, "")
	d.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if err := RunPair(t.Context(), d, t.TempDir(), testRunID, Pair{Call: m01, Hold: 90 * time.Second}); err == nil || len(f.called(" rm -f ")) != 2 {
		t.Errorf("RunPair() = %v and removed %q; want an error and both UAs gone", err, f.called(" rm -f "))
	}
}

func TestRunPairRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		left  string
		hold  time.Duration
		later *LaterCalls
		want  string
	}{
		"a UA of another run":              {"dravoip-g0b-ua-b\n", 90 * time.Second, nil, "dravoip-g0b-ua-b"},
		"a hold too short":                 {"", 10 * time.Second, nil, "shorter"},
		"a hold short for the later calls": {"", 90 * time.Second, &LaterCalls{Call: g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 5 * time.Second}, Max: 9}, "shorter"},
	} {
		f, d := pairLab(t, tc.left)
		err := RunPair(t.Context(), d, t.TempDir(), testRunID, Pair{Call: m01, Hold: tc.hold, Later: tc.later})
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(f.called(" run -d ")) > 0 {
			t.Errorf("%s: RunPair() = %v after %q; want an error with %q and no UA", name, err, f.called(" run -d "), tc.want)
		}
	}
}
