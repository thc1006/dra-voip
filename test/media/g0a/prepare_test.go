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
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// midMagnitude is the tone.Magnitude of the middle second of s at freq.
func midMagnitude(s []int16, freq float64) float64 {
	mid := len(s)/2 - 4000
	x := make([]float64, 8000)
	for i := range x {
		x[i] = float64(s[mid+i])
	}
	return tone.Magnitude(x, freq, 8000, tone.Rect)
}

func TestPrepareLayout(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	g := topology.G0a()
	if err := Prepare(dir, "r1", g, m01); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, RunIDFile)); err != nil || string(b) != "r1\n" {
		t.Errorf("%s = %q, %v; want the run ID", RunIDFile, b, err)
	}
	for _, d := range []string{"kamailio", "ua-a/in", "ua-a/out", "ua-b/in", "ua-b/out", "capture", "logs"} {
		if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", d, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0.cfg")); err != nil || !bytes.Equal(b, kamailio.G0) {
		t.Errorf("kamailio/g0.cfg differs from kamailio.G0: %v", err)
	}
	var sets bytes.Buffer
	if err := kamailiocfg.WriteSets(&sets, g); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-sets.cfg")); err != nil || !bytes.Equal(b, sets.Bytes()) {
		t.Errorf("kamailio/g0-sets.cfg differs from WriteSets: %v", err)
	}
	for _, tc := range []struct {
		ua         string
		own, other float64
	}{{"ua-a", 643, 1031}, {"ua-b", 1031, 643}} {
		s := wantTone(t, dir, tc.ua, tc.own, tc.other)
		// The callee's 30 s plus 10 s, so the tone never loops.
		if len(s) != (30+10)*8000 {
			t.Errorf("%s: %d samples", tc.ua, len(s))
		}
	}
}

// wantTone reads ua's play file in dir and fails unless its middle second
// holds own at nearly full amplitude and other under a hundredth of it.
func wantTone(t *testing.T, dir, ua string, own, other float64) []int16 {
	t.Helper()
	info, s, err := wav.Read(filepath.Join(dir, ua, "in/tone.wav"))
	if err != nil {
		t.Fatal(err)
	}
	if info.SampleRate != 8000 {
		t.Errorf("%s: %d Hz", ua, info.SampleRate)
	}
	// A full tone's magnitude over 8000 samples is ToneAmplitude*8000/2.
	if o, x := midMagnitude(s, own), midMagnitude(s, other); o < 0.9*ToneAmplitude*4000 || x*100 > o {
		t.Errorf("%s: %v Hz at %g, %v Hz at %g", ua, own, o, other, x)
	}
	return s
}

func TestPrepareToneByUA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	if err := Prepare(dir, "r1", topology.G0a(), Call{"ua-c", "ua-d", 20 * time.Second}); err != nil {
		t.Fatal(err)
	}
	wantTone(t, dir, "ua-c", 1523, 1987)
	wantTone(t, dir, "ua-d", 1987, 1523)
}

func TestPrepareRefusesNonEmpty(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(dir, "r1", topology.G0a(), m01); err == nil {
		t.Error("Prepare accepted a non-empty directory")
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "x" {
		t.Errorf("keep = %q, %v", b, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("Prepare wrote into %s: %v", dir, entries)
	}
}

func TestPrepareClaim(t *testing.T) {
	// Of two runs that find the directory empty at once, one claims it.
	for range 10 {
		dir := filepath.Join(t.TempDir(), "run")
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, id := range []string{"r1", "r2"} {
			wg.Go(func() { errs[i] = Prepare(dir, id, topology.G0a(), m01) })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("Prepare twice on one directory: %v and %v, want one error", errs[0], errs[1])
		}
	}
	// The claim is what keeps the second run out.
	dir := t.TempDir()
	if err := claim(dir, "r1"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, claim(dir, "r2"), "claimed by another run")
	if b, _ := os.ReadFile(filepath.Join(dir, RunIDFile)); string(b) != "r1\n" {
		t.Errorf("%s = %q after a second claim", RunIDFile, b)
	}
}
