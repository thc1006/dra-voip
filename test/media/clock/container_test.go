//go:build clockprobe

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

package clock_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/thc1006/dra-voip/test/media/clock"
)

// TestContainerProbes checks the record that
// hack/lab/clockprobe/container_test.sh names in CLOCKPROBE_RECORD. Both ends
// read one kernel's clock, so theta is 0 and lies within every probe's bounds.
func TestContainerProbes(t *testing.T) {
	path := os.Getenv("CLOCKPROBE_RECORD")
	if path == "" {
		t.Fatal("CLOCKPROBE_RECORD is not set; run hack/lab/clockprobe/container_test.sh")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := clock.ParseProbes(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	lost := 0
	for _, p := range rec.Probes {
		if p.Lost {
			lost++
			continue
		}
		if b := clock.ProbeBounds(p); b.Upper < 0 || b.Lower > 0 {
			t.Errorf("probe %d: bounds %+v exclude 0", p.Seq, b)
		}
		if p.VM.BootID != rec.Host.BootID {
			t.Errorf("probe %d: VM boot ID %s, host's %s", p.Seq, p.VM.BootID, rec.Host.BootID)
		}
	}
	// 20 s at 2 ms is 10000 probes; a short record would pass too easily.
	if n := len(rec.Probes); n < 5000 || lost*100 > n {
		t.Errorf("%d probes, %d lost; want at least 5000 and at most 1%% lost", n, lost)
	}
	if stepped, why := clock.StepHappened(rec); stepped {
		t.Errorf("step: %s", why)
	}
	if ok, i, j := clock.Feasible(rec.Probes, 0.25); !ok {
		t.Errorf("probes %d and %d do not fit the rate bound", i, j)
	}
	// Each probe's epsilon at its own T2; the first has no probe before it.
	eps, err := clock.PreRun(rec.Probes, rec.Probes[1].T1, rec.Probes[len(rec.Probes)-1].T1, 0.25)
	if err != nil || eps >= 2e6 {
		t.Errorf("largest epsilon %.0f ns, %v; want under 2 ms", eps, err)
	}
	t.Logf("%d probes, %d lost, gaps %d, largest epsilon %.0f ns", len(rec.Probes), lost, rec.Gaps, eps)
}
