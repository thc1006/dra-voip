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
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// TestNetemRecord records the netem a run was given, and the analysis
// reads the delay it may add from that record.
func TestNetemRecord(t *testing.T) {
	dir, nm := t.TempDir(), lab.Netem{DelayMs: 60, JitterMs: 20}
	n := &hostNetem{dir: dir, netem: nm}
	c := netemCalibration{Taps: []tapCalibration{{Tap: "lm-ua-2", UA: "ua-b"}}}
	if err := n.writeCalibration(c, nil, nil); err != nil {
		t.Fatal(err)
	}
	var rec lab.Netem
	b, err := os.ReadFile(filepath.Join(dir, netemCalibrationFile))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil || rec != nm {
		t.Errorf("calibration.json has netem %+v (%v), want %+v", rec, err, nm)
	}
	if run, err := RunNetem(dir); err != nil || run == nil || *run != nm {
		t.Errorf("RunNetem = %+v, %v; want %+v", run, err, nm)
	}
	if run, err := RunNetem(t.TempDir()); err != nil || run != nil {
		t.Errorf("RunNetem without a record = %+v, %v; want none", run, err)
	}
	got, err := netemDelays(dir)
	if want := map[string]time.Duration{"ua-b": 80 * time.Millisecond}; err != nil || !maps.Equal(got, want) {
		t.Errorf("netemDelays = %v, %v; want %v", got, err, want)
	}
}

// TestNetemOfItem puts the netem of the run's item on the taps, and the
// design's when the item names none.
func TestNetemOfItem(t *testing.T) {
	for _, tc := range []struct {
		item *Item
		want string
	}{
		{&Item{Netem: &lab.Netem{DelayMs: 60, JitterMs: 20}}, "netem limit 1000 delay 60ms 20ms"},
		{&Item{}, "netem limit 1000 delay 150ms 140ms"},
		{nil, "netem limit 1000 delay 150ms 140ms"},
	} {
		l, f := newTCLab(t)
		taps := stopRelayTaps(t)
		// The last tc command fails, so no calibration follows.
		last := taps[len(taps)-1]
		l.fail = "sudo -n -- " + strings.Join(lab.NetemAdd(last.Tap, last.Src, last.Dst, last.Port, lab.DefaultNetem)[3], " ")
		rc := RunContext{RunID: "20261214T000000Z-a1b2", Dir: t.TempDir(), Item: tc.item}
		if _, _, err := (labOps{testDeps(t, f)}).startNetem(t.Context(), rc, taps); err == nil {
			t.Fatalf("item %+v: startNetem = nil, want the tc error", tc.item)
		}
		if got := f.called("netem limit"); len(got) != 2 || !strings.HasSuffix(got[0], tc.want) || !strings.HasSuffix(got[1], tc.want) {
			t.Errorf("item %+v: netem added %q, want two of %q", tc.item, got, tc.want)
		}
	}
}

// TestNetemCalibrateOwn judges a run's probes against the run's netem:
// delays spread over 40 to 80 ms hold under 60 and 20 ms only.
func TestNetemCalibrateOwn(t *testing.T) {
	_, f := calibrationLab(t, func(_ string, i int) time.Duration {
		return 40*time.Millisecond + time.Duration(40*(float64(i)+0.5)/250*1e6)
	})
	for _, tc := range []struct {
		nm    lab.Netem
		holds bool
	}{{lab.Netem{DelayMs: 60, JitterMs: 20}, true}, {lab.DefaultNetem, false}} {
		n, _, err := startNetem(t.Context(), testDeps(t, f), t.TempDir(), stopRelayTaps(t), tc.nm)
		if err != nil {
			t.Fatal(err)
		}
		why, err := n.calibrate(t.Context(), "20261214T000000Z-a1b2")
		if err != nil || (len(why) == 0) != tc.holds {
			t.Errorf("netem %+v: calibrate = %q, %v; want holds %t", tc.nm, why, err, tc.holds)
		}
		if err := n.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
