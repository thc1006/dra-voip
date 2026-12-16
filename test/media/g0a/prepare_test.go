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
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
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
	if err := Prepare(dir, "r1", g, m01, 0, "podman"); err != nil {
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
	var variant bytes.Buffer
	if err := kamailiocfg.WriteVariant(&variant, kamailiocfg.Variant{}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-variant.cfg")); err != nil || !bytes.Equal(b, variant.Bytes()) {
		t.Errorf("kamailio/g0-variant.cfg differs from M01's WriteVariant: %v", err)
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

func TestCallFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	c := Call{"ua-b", "ua-a", 7 * time.Second}
	if err := Prepare(dir, "r1", topology.G0a(), c, 0, "podman"); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadCall(dir); err != nil || got != c {
		t.Errorf("ReadCall = %+v, %v; want %+v", got, err, c)
	}
	for _, bad := range []string{`{"caller": "ua-a", "callee": "ua-b", "duration": "forever"}`, `{"caller": "ua-a"}`, `{"caller": "ua-a", "callee": "ua-b", "duration": "20s", "x": 1}`} {
		if err := os.WriteFile(filepath.Join(dir, CallFile), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadCall(dir); err == nil {
			t.Errorf("ReadCall took %s", bad)
		}
	}
	if _, err := ReadCall(t.TempDir()); err == nil || !strings.Contains(err.Error(), CallFile) {
		t.Errorf("ReadCall without %s: %v", CallFile, err)
	}
}

// The chart's Kamailio of a G2 run runs g2.cfg: no G0 config is laid out.
func TestPrepareG2(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	g := topology.G0a()
	g.G2 = true
	if err := Prepare(dir, "r1", g, m01, 0, "podman"); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "kamailio")); err != nil || len(entries) > 0 {
		t.Errorf("kamailio/ has %v, %v; want it empty", entries, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ua-a/in")); err != nil {
		t.Error(err)
	}
}

func TestPrepareToneByUA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	if err := Prepare(dir, "r1", topology.G0a(), Call{"ua-c", "ua-d", 20 * time.Second}, 0, "podman"); err != nil {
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
	if err := Prepare(dir, "r1", topology.G0a(), m01, 0, "podman"); err == nil {
		t.Error("Prepare accepted a non-empty directory")
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "x" {
		t.Errorf("keep = %q, %v", b, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("Prepare wrote into %s: %v", dir, entries)
	}
}

func TestPrepareRefusesCall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	if err := Prepare(dir, "r1", topology.G0a(), Call{"ua-a", "ua-a", 20 * time.Second}, 0, "podman"); err == nil {
		t.Error("Prepare accepted a call from ua-a to itself")
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Prepare left %s: %v", dir, err)
	}
}

func TestPrepareClaim(t *testing.T) {
	// Of two runs that find the directory empty at once, one claims it.
	for range 10 {
		dir := filepath.Join(t.TempDir(), "run")
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, id := range []string{"r1", "r2"} {
			wg.Go(func() { errs[i] = Prepare(dir, id, topology.G0a(), m01, 0, "podman") })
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

func TestPlaySpec(t *testing.T) {
	got, err := PlaySpec(topology.G0a(), "ua-b", m01, 0, Tone{100, 32})
	// The callee's 30 s plus 10 s, so pjsua never loops it.
	want := playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 100, Seconds: 40}
	if err != nil || got != want {
		t.Errorf("PlaySpec = %+v, %v; want %+v", got, err, want)
	}
	for _, c := range []struct {
		ua string
		tn Tone
	}{{"ua-c", DefaultTone}, {"ua-a", Tone{0, 32}}, {"ua-a", Tone{32768, 32}}, {"ua-a", Tone{100, 0}}} {
		if _, err := PlaySpec(topology.G0a(), c.ua, m01, 0, c.tn); err == nil {
			t.Errorf("PlaySpec accepted %s with tone %+v in %+v", c.ua, c.tn, m01)
		}
	}
	if _, err := PlaySpec(topology.G0a(), "ua-a", Call{"ua-a", "ua-a", 20 * time.Second}, 0, Tone{100, 32}); err == nil {
		t.Error("PlaySpec accepted a call to itself")
	}
}

func TestPlaySpecPhase(t *testing.T) {
	// Seed k picks phase 2*pi*k/32, k taken modulo 32.
	for _, c := range []struct {
		seed  uint64
		phase float64
	}{{0, 0}, {1, math.Pi / 16}, {8, math.Pi / 2}, {31, 31 * math.Pi / 16}, {32, 0}, {33, math.Pi / 16}} {
		s, err := PlaySpec(topology.G0a(), "ua-b", m01, c.seed, DefaultTone)
		if err != nil || math.Abs(s.Phase-c.phase) > 1e-12 {
			t.Errorf("seed %d: phase %v, %v; want %v", c.seed, s.Phase, err, c.phase)
		}
	}
}

func TestPrepareDocker(t *testing.T) {
	// Only the out directories differ: on rootful docker, uid 10001 in the
	// UA containers writes to them as itself, and the sticky bit keeps
	// other users from replacing what it wrote.
	for runtime, out := range map[string]fs.FileMode{"podman": 0o755, "docker": 0o777 | fs.ModeSticky} {
		dir := filepath.Join(t.TempDir(), "run")
		if err := Prepare(dir, "r1", topology.G0a(), m01, 0, runtime); err != nil {
			t.Fatal(err)
		}
		for d, want := range map[string]fs.FileMode{"ua-a": 0o755, "ua-a/in": 0o755, "ua-a/out": out, "ua-b/out": out, "capture": 0o755} {
			fi, err := os.Stat(filepath.Join(dir, d))
			if err != nil {
				t.Errorf("%s: %v", runtime, err)
			} else if m := fi.Mode() & (fs.ModePerm | fs.ModeSticky); m != want {
				t.Errorf("%s: %s is %v, want %v", runtime, d, m, want)
			}
		}
	}
}

func TestPrepareWritesMarkers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	if err := Prepare(dir, "r1", topology.G0a(), Call{"ua-c", "ua-d", 20 * time.Second}, 8, "podman"); err != nil {
		t.Fatal(err)
	}
	for ua, f := range map[string]float64{"ua-c": 1523, "ua-d": 1987} {
		_, got, err := wav.Read(filepath.Join(dir, ua, "in/tone.wav"))
		if err != nil {
			t.Fatal(err)
		}
		// Seed 8 is phase pi/2.
		want := playfile.Build(playfile.Spec{UA: ua, Freq: f, Amplitude: ToneAmplitude, Phase: math.Pi / 2, Seconds: 40})
		if !slices.Equal(got, want) {
			t.Errorf("%s/in/tone.wav is not %s's play file at phase pi/2", ua, ua)
		}
		for _, s := range []int{0, 39} {
			if len(got) < (s+1)*8000 || !slices.Equal(got[s*8000:s*8000+160], playfile.Marker(ua, s, ToneAmplitude)) {
				t.Errorf("%s: no marker at second %d", ua, s)
			}
		}
	}
}

// prepared prepares ua-c calling ua-d with seed 13 and tn, and returns
// both play files.
func prepared(t *testing.T, tn Tone) map[string][]byte {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run")
	if err := PrepareTone(dir, "r1", topology.G0a(), Call{"ua-c", "ua-d", 20 * time.Second}, 13, tn, "podman"); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, ua := range []string{"ua-c", "ua-d"} {
		b, err := os.ReadFile(filepath.Join(dir, ua, "in/tone.wav"))
		if err != nil {
			t.Fatal(err)
		}
		out[ua] = b
	}
	return out
}

func TestPrepareReadsOracleTone(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's 8192 and 32 write what Prepare writes.
	dir := filepath.Join(t.TempDir(), "run")
	if err := Prepare(dir, "r1", topology.G0a(), Call{"ua-c", "ua-d", 20 * time.Second}, 13, "podman"); err != nil {
		t.Fatal(err)
	}
	for ua, got := range prepared(t, OracleTone(p)) {
		if want, err := os.ReadFile(filepath.Join(dir, ua, "in/tone.wav")); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: the fixture's tone differs from the default: %v", ua, err)
		}
	}
	p.Tone.Amplitude, p.Tone.Phases = 4096, 8
	files := prepared(t, OracleTone(p))
	for ua, f := range map[string]float64{"ua-c": 1523, "ua-d": 1987} {
		_, got, err := wav.Read(writeTemp(t, files[ua]))
		if err != nil {
			t.Fatal(err)
		}
		if peak := slices.Max(got); peak > 4096 || peak < 4000 {
			t.Errorf("%s: peak %d, want just under 4096", ua, peak)
		}
		// Seed 13 is phase 2*pi*5/8.
		want := playfile.Build(playfile.Spec{UA: ua, Freq: f, Amplitude: 4096, Phase: 2 * math.Pi * 5 / 8, Seconds: 40})
		if !slices.Equal(got, want) {
			t.Errorf("%s: not the play file at amplitude 4096 and phase 5 of 8", ua)
		}
	}
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tone.wav")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
