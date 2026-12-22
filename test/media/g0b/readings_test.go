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
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// TestReadingsFork reads the fork's UA's wavpoll.txt too, on its VM.
func TestReadingsFork(t *testing.T) {
	rc := RunContext{Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "X01", Variant: "second"}}}
	for ua, start := range map[string]string{"ua-a": "10", "ua-b": "11", "ua-d": "12"} {
		if err := os.MkdirAll(filepath.Join(rc.Dir, ua, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rc.Dir, ua, "out", "wavpoll.txt"), []byte(start+"000000000 "+start+"010000000 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rs, err := readings(rc, lab.G0b(), g0a.Call{Caller: "ua-a", Callee: "ua-b"})
	if want := (Reading{"ua-2", "wavpoll", 12000 * ms}); err != nil || len(rs) != 6 || !slices.Contains(rs, want) {
		t.Errorf("readings %+v, %v; want 6 with %+v", rs, err, want)
	}
}

func TestReadings(t *testing.T) {
	rc := RunContext{Dir: t.TempDir(), Sets: Sets{Clock: []string{"ua-1", "ua-2"}}}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b"}
	for _, ua := range []string{"ua-a", "ua-b"} {
		if err := os.MkdirAll(filepath.Join(rc.Dir, ua, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readings(rc, lab.G0b(), c); err == nil {
		t.Error("readings without wavpoll.txt")
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		if err := os.WriteFile(filepath.Join(rc.Dir, ua, "out", "wavpoll.txt"), []byte("10000000000 10010000000 0\n10170000000 10180000000 44\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rs, err := readings(rc, lab.G0b(), c)
	if err != nil || len(rs) != 8 || rs[0] != (Reading{"ua-1", "wavpoll", 10000 * ms}) || rs[7] != (Reading{"ua-2", "wavpoll", 10180 * ms}) {
		t.Errorf("readings %+v, %v", rs, err)
	}
	// An injection timed on worker-a's clock adds its two ends; one on the
	// lab host's adds none.
	at, at2 := time.Unix(10, 5e8), time.Unix(10, 6e8)
	ins := []runjson.Injection{{ID: "stop", Observer: "pidwatch", Host: "worker-a", EMin: &at, EMax: &at2},
		{ID: "block", Observer: "nftclock", Host: lab.HostRole, EMin: &at, EMax: &at2}}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "injections"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := lab.WriteRecord(filepath.Join(rc.Dir, injectionsFile), ins); err != nil {
		t.Fatal(err)
	}
	if got, err := readings(rc, lab.G0b(), c); err != nil || len(got) != 10 || got[0] != (Reading{"worker-a", "pidwatch", 10500 * ms}) || got[1].At != 10600*ms {
		t.Errorf("readings with injections %+v, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "clock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(probeFile(rc, "ua-1"), []byte(probeLines(9800, 300, 0, 0)+"final 0 0 vmboot 200 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Session{Readings: rs, PreRun: []PreRunResult{{VM: "ua-1", From: HostNS(9900 * ms), To: HostNS(10000 * ms)}}}
	sum := summaries(rc, s)
	if u := sum["ua-1"]; !u.FinalReported || u.Uncovered != 0 || u.LastReadingAt == nil || *u.LastReadingAt != int64(10180*ms) {
		t.Errorf("ua-1 summary %+v", u)
	}
	if sum["ua-2"].FinalReported {
		t.Error("ua-2 without a probe record has a final line")
	}
}

func TestStepped(t *testing.T) {
	if stepped([]string{"Selected source 10.78.0.1"}) || !stepped([]string{"System clock was stepped by 0.5 seconds"}) {
		t.Error("stepped")
	}
}
