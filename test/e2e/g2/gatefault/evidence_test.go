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

package gatefault

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

func write(t *testing.T, name, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadHits(t *testing.T) {
	got, err := ReadHits(write(t, "fault-hits.log", "drain/before-close pause\ngate/offer-admitted pause\n"))
	if want := []string{"drain/before-close pause", "gate/offer-admitted pause"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("ReadHits = %q, %v; want %q", got, err, want)
	}
	got, err = ReadHits(write(t, "fault-hits.log", "drain/before-close pause\ngate/offer-admitted pause"))
	if want := []string{"drain/before-close pause", "gate/offer-admitted pause"}; err == nil || !slices.Equal(got, want) {
		t.Errorf("ReadHits of a cut file = %q, %v; want %q and an error", got, err, want)
	}
}

func TestReadHold(t *testing.T) {
	got, err := ReadHold(write(t, "hold.log", "1766051000000000000 armed\n1766051000050000000 hit gate/offer-admitted\n"))
	want := []HoldEvent{{time.Unix(1766051000, 0), "armed"}, {time.Unix(1766051000, 50e6), "hit gate/offer-admitted"}}
	if err != nil || !slices.EqualFunc(got, want, func(a, b HoldEvent) bool { return a.At.Equal(b.At) && a.What == b.What }) {
		t.Errorf("ReadHold = %v, %v; want %v", got, err, want)
	}
	for _, bad := range []string{"armed\n", "1766051000000000000\n", "x armed\n"} {
		if _, err := ReadHold(write(t, "hold.log", bad)); err == nil {
			t.Errorf("ReadHold(%q) read without an error", bad)
		}
	}
}

func TestReadClosed(t *testing.T) {
	const epoch = "4f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"
	log := `time=2026-12-18T10:00:00.1Z level=INFO msg="drain requested" epoch=` + epoch + `
time=2026-12-18T10:00:00.3Z level=INFO msg="admission closed" epoch=` + epoch + ` sent=3 waited=51.2ms
time=2026-12-18T10:00:00.4Z level=INFO msg="admission closed" epoch=ffff sent=9 waited=1ms
time=2026-12-18T10:00:00.5Z level=INFO msg="drain requested" epoch=ffff
`
	got, err := ReadClosed([]byte(log), epoch)
	want := Closed{requested: time.Date(2026, 12, 18, 10, 0, 0, 1e8, time.UTC), At: time.Date(2026, 12, 18, 10, 0, 0, 3e8, time.UTC),
		sent: 3, waited: 51200 * time.Microsecond}
	if err != nil || !got.requested.Equal(want.requested) || !got.At.Equal(want.At) || got.sent != want.sent || got.waited != want.waited {
		t.Errorf("ReadClosed = %+v, %v; want %+v", got, err, want)
	}
	exact := `time=2026-12-18T10:00:00.3Z level=INFO msg="admission closed" epoch=` + epoch + ` sent=3 waited=51.2ms at=2026-12-18T10:00:00.300412Z` + "\n"
	if got, err := ReadClosed([]byte(exact), epoch); err != nil || !got.exact || !got.At.Equal(time.Date(2026, 12, 18, 10, 0, 0, 300412000, time.UTC)) {
		t.Errorf("ReadClosed with at = %+v, %v; want the record's own time", got, err)
	}
	if got, err := ReadClosed([]byte("time=x level=INFO msg=drained epoch="+epoch+" seq=4\n"), epoch); err != nil || !got.At.IsZero() {
		t.Errorf("ReadClosed without the lines = %+v, %v; want zero", got, err)
	}
}

func TestDrainedAt(t *testing.T) {
	const epoch = "4f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"
	log := "time=2026-12-18T10:00:09Z level=INFO msg=drained epoch=ffff seq=2\n" +
		"time=2026-12-18T10:00:12.5Z level=INFO msg=drained epoch=" + epoch + " seq=7\n"
	if got, want := DrainedAt([]byte(log), epoch), time.Date(2026, 12, 18, 10, 0, 12, 5e8, time.UTC); !got.Equal(want) {
		t.Errorf("DrainedAt = %v, want %v", got, want)
	}
	if got := DrainedAt([]byte(log), "eeee"); !got.IsZero() {
		t.Errorf("DrainedAt of an epoch without the line = %v, want zero", got)
	}
}

// A relay log without voip-relay's last line does not show how often the
// relay started RTPengine, or that RTPengine passed no checks.
func TestRelayLogEnd(t *testing.T) {
	const killed = "voip-relay run: rtpengine exited: signal: killed\n"
	for _, tc := range []struct {
		run, last, void string
		judge           func(dir string) ([]g1.Observation, error)
	}{
		{"m17", killed, "m17v2-ends void", M17},
		{"m17bc", "voip-relay run: socket 127.0.0.1:26002 of relayBackend is not rtpengine's\n", "m17bc-refused void", M17BeforeChild},
		{"ng05", killed, "ng05-ended void", NG05},
	} {
		dir := kindRun(t, tc.run)
		rewrite(t, filepath.Join(dir, "relay-R.log"), tc.last, "")
		if obs, err := tc.judge(dir); err != nil || !slices.Contains(kinds(obs), tc.void) {
			t.Errorf("%s without the last line of R's log: %q, %v; want %s", tc.run, kinds(obs), err, tc.void)
		}
	}
}
