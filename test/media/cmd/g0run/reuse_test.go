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

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mediacapture "github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestReuse(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var got []string
	var fail error
	pcap := rtpCapture(t, 0)
	reuseRun = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, c, later g0a.Call, offer []string, max int, nftclock string, done func([]mediacapture.UDP) bool) (g0a.Session, error) {
		got = []string{c.Caller + " " + c.Callee + " " + c.Duration.String(), later.Caller + " " + later.Callee + " " + later.Duration.String(),
			strings.Join(offer, ","), time.Duration(max).String(), nftclock}
		if done(nil) {
			return g0a.Session{}, errors.New("done before any call")
		}
		// ua-c heard ua-b's tone at a quarter of its amplitude.
		rec := tone.Sine(tone.Frequencies[1], g0a.ToneAmplitude/4, 0, 8000, 16000)
		writeCapture(t, dir, pcap, 2, 0)
		for _, f := range []string{"ua-c/out/rec.wav", "ua-d/out/rec.wav"} {
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
				return g0a.Session{}, err
			}
		}
		err := errors.Join(os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644),
			wav.Write(filepath.Join(dir, "ua-c/out/rec.wav"), 8000, rec),
			wav.Write(filepath.Join(dir, "ua-d/out/rec.wav"), 8000, make([]int16, 16000)))
		return g0a.Session{}, errors.Join(err, fail)
	}
	t.Cleanup(func() { reuseRun = g0a.RunReuse })
	root := t.TempDir()
	code, stdout, stderr := run2("reuse", "-out-root", root, "-strict-source", "-max", "9", "-nftclock", "nft")
	abs, _ := filepath.Abs("nft")
	want := []string{"ua-a ua-b 10s", "ua-c ua-d 5s", "strict-source", "9ns", abs}
	if code != 0 || !slices.Equal(got, want) || stderr != "" {
		t.Fatalf("exit %d, stderr %q, ran %q; want 0 and %q", code, stderr, got, want)
	}
	dir, out, _ := strings.Cut(stdout, "\n")
	b, err := os.ReadFile(filepath.Join(dir, "reuse.json"))
	if err != nil || string(b) != out {
		t.Fatalf("reuse.json %q, %v; want stdout's %q", b, err, out)
	}
	var r reuseOut
	if err := json.Unmarshal(b, &r); err != nil || !r.Heard || r.Levels["ua-d"] > 0.01 || r.Levels["ua-c"] < 0.2 || r.Levels["ua-c"] > 0.3 ||
		r.NotCovered == "" || !slices.Equal(r.OfferFlags, []string{"strict-source"}) {
		t.Errorf("reuse.json %s, %v; want ua-b's tone heard at ua-c only, not covered, strict-source", b, err)
	}

	pcap = pcap[:len(pcap)-3]
	if code, _, stderr := run2("reuse", "-out-root", root); code != 1 || !strings.Contains(stderr, "g0run reuse: bridge.pcap ends inside a record") {
		t.Errorf("cut capture: exit %d, stderr %q; want 1 and the cut", code, stderr)
	}
	fail = errors.New("no capture")
	if code, _, stderr := run2("reuse", "-out-root", root); code != 1 || !strings.Contains(stderr, "g0run reuse: no capture") || got[2] != "" || got[3] != "80ns" {
		t.Errorf("failed run: exit %d, stderr %q, ran %q; want 1, the error, no flags and 80 calls", code, stderr, got)
	}
	for _, args := range [][]string{{"reuse"}, {"reuse", "-out-root", root, "extra"}, {"reuse", "-out-root", root, "-max", "0"}} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage: g0run reuse -out-root DIR") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
}
