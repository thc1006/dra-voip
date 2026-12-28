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
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// loadedModules has checkLoaded find all but missing.
func loadedModules(t *testing.T, missing string) {
	old := checkLoaded
	t.Cleanup(func() { checkLoaded = old })
	checkLoaded = func(need ...string) (runjson.Reason, error) {
		if slices.Contains(need, missing) {
			return runjson.Reason("precondition/kernel-module: " + missing + " not loaded"), nil
		}
		return "", nil
	}
}

// formalDelay is evenly spread over the formal runs' 80 to 220 ms.
func formalDelay(_ string, i int) time.Duration {
	return 80*time.Millisecond + time.Duration((float64(i)+0.5)/250*float64(140*time.Millisecond))
}

func TestStartUANetem(t *testing.T) {
	loadedModules(t, "")
	l, f := calibrationLab(t, formalDelay)
	dir := t.TempDir()
	stop, err := StartUANetem(t.Context(), testDeps(t, f), dir, "20261228T000000Z-a1b2", "ua-a", "ua-b")
	if err != nil {
		t.Fatal(err)
	}
	for tap, dst := range map[string]string{"lm-ua-1": "10.77.0.21", "lm-ua-2": "10.77.0.22"} {
		// Any relay may send, so the filter has no source.
		if got := f.called("tc filter add dev " + tap + " parent 1: protocol ip prio 1 u32 match ip dst " + dst + "/32 match ip protocol 17 0xff match ip dport 4000 0xfffe "); len(got) != 1 {
			t.Errorf("filters on %s: %q, want one for %s", tap, got, dst)
		}
		if got := f.called("tc qdisc add dev " + tap + " parent 1:2 handle 20: netem limit 1000 delay 150ms 70ms"); len(got) != 1 || !l.attached[tap] {
			t.Errorf("netem on %s: %q, attached %v; want 150 ms with 70 ms of jitter", tap, got, l.attached[tap])
		}
	}
	if err := stop(t.Context()); err != nil || l.attached["lm-ua-1"] || l.attached["lm-ua-2"] {
		t.Errorf("stop() = %v, attached %v; want no netem left", err, l.attached)
	}
	var c netemCalibration
	var reads []tcRead
	if err := readJSON(filepath.Join(dir, netemCalibrationFile), &c); err != nil || !c.Accepted || c.DelayMs != 150 || c.JitterMs != 70 {
		t.Errorf("calibration.json %+v, %v; want 150 and 70 ms accepted", c, err)
	}
	if err := readJSON(filepath.Join(dir, tcQdiscFile), &reads); err != nil || len(reads) != 10 {
		t.Errorf("tc-qdisc.json has %d reads, %v; want five of each tap", len(reads), err)
	}
}

// A netem that did not start or hold is taken off, and never loads a module.
func TestStartUANetemFails(t *testing.T) {
	for _, tc := range []struct {
		name, missing, want string
		lab                 func(*tcLab)
		delay               func(string, int) time.Duration
	}{
		{name: "a module is missing", missing: "sch_netem", want: "sch_netem not loaded"},
		{name: "a tap has a qdisc", want: "lm-ua-2 has a fq_codel root qdisc", lab: func(l *tcLab) { l.other["lm-ua-2"] = "fq_codel" }},
		{name: "tc fails", want: "RTNETLINK answers", lab: func(l *tcLab) {
			l.fail = "sudo -n -- tc qdisc add dev lm-ua-1 parent 1:2 handle 20: netem limit 1000 delay 150ms 70ms"
		}},
		{name: "no jitter", want: "from uniform in 80 to 220 ms", delay: func(string, int) time.Duration { return 150 * time.Millisecond }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loadedModules(t, tc.missing)
			if tc.delay == nil {
				tc.delay = formalDelay
			}
			l, f := calibrationLab(t, tc.delay)
			if tc.lab != nil {
				tc.lab(l)
			}
			stop, err := StartUANetem(t.Context(), testDeps(t, f), t.TempDir(), "20261228T000000Z-a1b2", "ua-a")
			if stop != nil || err == nil || !strings.Contains(err.Error(), tc.want) || l.attached["lm-ua-1"] {
				t.Errorf("StartUANetem() = %v, attached %v; want an error with %q and nothing attached", err, l.attached, tc.want)
			}
			if got := f.called("sudo -n -- tc "); tc.missing != "" && len(got) > 0 {
				t.Errorf("without a module it ran %q", got)
			}
		})
	}
}
