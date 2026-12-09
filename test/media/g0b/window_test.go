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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
)

func parse(t *testing.T, record string) []clock.Probe {
	r, err := clock.ParseProbes(strings.NewReader(record))
	if err != nil {
		t.Fatal(err)
	}
	return r.Probes
}

func TestPreRunWarmup(t *testing.T) {
	// The first probe has an ordinary delay, t2 before t3: it is in the
	// warm-up, so nothing must answer before it.
	if r, last, ok := window(parse(t, probeLines(0, 5100, 3, 0.2))); last < 0 || !ok || r.Warmup != warmupProbes {
		t.Errorf("an ordinary record: %+v, last %d, filled %v", r, last, ok)
	}
	// No probe after the warm-up arrives once an earlier one is answered:
	// every t3 is later than each later t2.
	var b strings.Builder
	b.WriteString("host hostboot 100 5\n")
	for i := range int64(6000) {
		t1 := strconv.FormatInt(i*2e6, 10)
		b.WriteString(strconv.FormatInt(i, 10) + " " + t1 + " " + t1 + " " + strconv.FormatInt(1e15-i*2e6, 10) + " " + t1 + " 0 0 vmboot 200 7\n")
	}
	if _, last, ok := window(parse(t, b.String())); last != -1 || ok {
		t.Errorf("no start: last %d, filled %v", last, ok)
	}
}

func TestPreRunWindowOnHostClock(t *testing.T) {
	// The VM's clock 40 s behind the host's: the window is on the host's.
	ps := parse(t, probeLines(5000, 6000, -40000, 0.1))
	r, last, ok := window(ps)
	if r.From != HostNS(5100*time.Millisecond) || r.To-r.From != HostNS(10*time.Second) || r.Evaluated != 5001 ||
		HostNS(ps[0].T1) >= r.From || !ok || ps[last].T1 != int64(r.To) {
		t.Errorf("window %+v, last %d, filled %v", r, last, ok)
	}
	if _, _, ok := window(ps[:5050]); ok {
		t.Error("a record ending 2 ms before the window's end is filled")
	}
}

func TestPreRunWindowSpansTenSeconds(t *testing.T) {
	// The probe at 10 s is gone: the last before it is at 9.998 s, as on
	// the lab, so the window ends at the next one, at 10.002 s.
	ps := parse(t, probeLines(5000, 6000, 0, 0.1))
	ps = append(ps[:5050:5050], ps[5051:]...)
	r, last, ok := window(ps)
	if r.To-r.From != HostNS(10002*time.Millisecond) || !ok || ps[last].T1 != int64(r.To) || r.Evaluated != 5001 {
		t.Errorf("window %+v, last %d, filled %v; want 10.002 s", r, last, ok)
	}
	if _, _, ok := window(ps[:5050]); ok {
		t.Error("a record ending at 9.998 s is filled")
	}
}
