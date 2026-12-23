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
	"context"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// probesOn returns Probes over records already written, one per VM.
func probesOn(t *testing.T, d Deps, records map[string]string) *Probes {
	p := &Probes{d: d}
	dir := t.TempDir()
	for _, vm := range slices.Sorted(maps.Keys(records)) {
		f := filepath.Join(dir, "probe-"+vm+".txt")
		if err := os.WriteFile(f, []byte(records[vm]), 0o600); err != nil {
			t.Fatal(err)
		}
		p.vms, p.files, p.procs = append(p.vms, vm), append(p.files, f), append(p.procs, &fakeProc{})
	}
	p.clock = p.vms
	return p
}

// preRunOf runs the pre-run check over records by VM.
func preRunOf(t *testing.T, records map[string]string) (map[string]PreRunResult, Deps) {
	d := testDeps(t, newLabFake(t))
	rs, err := probesOn(t, d, records).PreRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]PreRunResult{}
	for _, r := range rs {
		out[r.VM] = r
	}
	return out, d
}

// The worked vector: host window 100000 to 110000 ms, a probe every 2 ms,
// no delay, read at 112000 ms; ua-2's clock 69600 ms behind. The window
// is on the host's t1, after 50 probes of warm-up.
func TestPreRunVector69600(t *testing.T) {
	r, _ := preRunOf(t, map[string]string{
		"ua-1": probeLines(99900, 6051, 0, 0),
		"ua-2": probeLines(99900, 6051, -69600, 0),
	})
	ua1, ua2 := r["ua-1"], r["ua-2"]
	if ua1.Evaluated != 5001 || ua1.EpsilonMs != 0 || ua1.Reason != "" || ua1.Warmup != 50 ||
		ua1.From != HostNS(100000*time.Millisecond) || ua1.To != HostNS(110000*time.Millisecond) {
		t.Errorf("ua-1: %+v", ua1)
	}
	if ua2.Evaluated != 5001 || ua2.EpsilonMs != 69600 || !strings.HasPrefix(ua2.Reason, "declared-limit/epsilon-rel: ua-2: 69600.000 ms") {
		t.Errorf("ua-2: %+v", ua2)
	}
}

func TestPreRunRecordNotYetCreated(t *testing.T) {
	// The probe creates its record once it has started; the check can
	// look before that.
	d := testDeps(t, newLabFake(t))
	p := probesOn(t, d, map[string]string{"ua-1": probeLines(99900, 6051, 0, 0)})
	if err := os.Rename(p.files[0], p.files[0]+".later"); err != nil {
		t.Fatal(err)
	}
	sleep := p.d.Sleep
	p.d.Sleep = func(ctx context.Context, dur time.Duration) error {
		_ = os.Rename(p.files[0]+".later", p.files[0])
		return sleep(ctx, dur)
	}
	r, err := p.PreRun(t.Context())
	if err != nil || len(r) != 1 || r[0].Reason != "" || r[0].Evaluated != 5001 {
		t.Errorf("pre-run %+v, %v", r, err)
	}
}

func TestPreRunRecordNeverCreated(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	p := probesOn(t, d, map[string]string{"ua-1": probeLines(99900, 6051, 0, 0)})
	if err := os.Remove(p.files[0]); err != nil {
		t.Fatal(err)
	}
	r, err := p.PreRun(t.Context())
	if err != nil || len(r) != 1 || !strings.Contains(r[0].Reason, "the probe never created its record; see clock/probe-ua-1.stderr") {
		t.Errorf("pre-run %+v, %v", r, err)
	}
}

func TestPreRunRecordBroken(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	p := probesOn(t, d, map[string]string{"ua-1": "not a probe record\n"})
	if r, err := p.PreRun(t.Context()); err == nil {
		t.Errorf("pre-run %+v of a broken record, want an error", r)
	}
}

// TestPreRunBounds covers the worked vector's offsets on either side, the 20 ms
// limit and a VM back from a memory snapshot 69.6 s behind while its
// chrony looks converged: only the probes show it.
func TestPreRunBounds(t *testing.T) {
	for _, tc := range []struct {
		theta, delay, eps float64
		reason            string
	}{
		{69600, 0, 69600, "declared-limit/epsilon-rel: ua-1: 69600.000 ms"},
		{-3, 0.2, 3.2, ""},
		{20, 0, 20, ""},
		{21, 0, 21, "declared-limit/epsilon-rel: ua-1: 21.000 ms"},
		{-69600, 0.15, 69600.15, "declared-limit/epsilon-rel: ua-1: "},
		{-0.28, 0.15, 0.43, ""},
	} {
		r, _ := preRunOf(t, map[string]string{"ua-1": probeLines(0, 6000, tc.theta, tc.delay)})
		got := r["ua-1"]
		if math.Abs(got.EpsilonMs-tc.eps) > 0.01 || !strings.HasPrefix(got.Reason, tc.reason) || (tc.reason == "") != (got.Reason == "") {
			t.Errorf("θ %v ms, delay %v ms: %+v", tc.theta, tc.delay, got)
		}
	}
}

func TestPreRunNoData(t *testing.T) {
	short := probeLines(0, 3000, 0, 0)
	lost := "host hostboot 100 5\n"
	for i := range 6000 {
		lost += "lost " + itoa(int64(i)) + " " + itoa(int64(i)*2e6) + " 0\n"
	}
	// The window's last probe is answered; none after it.
	tail := probeLines(0, 5051, 0, 0)
	for i := 5051; i < 5100; i++ {
		tail += "lost " + itoa(int64(i)) + " " + itoa(int64(i)*2e6) + " 0\n"
	}
	r, _ := preRunOf(t, map[string]string{"cp": short, "ua-1": lost, "ua-2": tail, "worker-a": ""})
	for vm, want := range map[string]string{
		"cp": "the record stopped", "ua-1": "no probe after the warm-up", "ua-2": "no probe answered 50ms after",
		"worker-a": "no probe after the warm-up",
	} {
		if got := r[vm].Reason; !strings.HasPrefix(got, "observation-requirement/probe-coverage: "+vm+": "+want) {
			t.Errorf("%s: %q, want %q", vm, got, want)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
