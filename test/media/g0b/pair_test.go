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
		left string
		hold time.Duration
		want string
	}{
		"a UA of another run": {"dravoip-g0b-ua-b\n", 90 * time.Second, "dravoip-g0b-ua-b"},
		"a hold too short":    {"", 10 * time.Second, "shorter"},
	} {
		f, d := pairLab(t, tc.left)
		err := RunPair(t.Context(), d, t.TempDir(), testRunID, Pair{Call: m01, Hold: tc.hold})
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(f.called(" run -d ")) > 0 {
			t.Errorf("%s: RunPair() = %v after %q; want an error with %q and no UA", name, err, f.called(" run -d "), tc.want)
		}
	}
}
