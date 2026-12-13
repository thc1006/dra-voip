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
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var testCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

func TestNetemTaps(t *testing.T) {
	relay, ua1, ua2 := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.21"), netip.MustParseAddr("10.77.0.22")
	for _, tc := range []struct {
		variant string
		purpose string
		want    []netemTap
	}{
		{"port-block", "robustness", []netemTap{{Tap: "lm-ua-2", UA: "ua-b", Src: relay, Dst: ua2, Port: 4000}}},
		{"stop-relay", "robustness", []netemTap{{Tap: "lm-ua-2", UA: "ua-b", Src: relay, Dst: ua2, Port: 4000}, {Tap: "lm-ua-1", UA: "ua-a", Src: relay, Dst: ua1, Port: 4000}}},
		{"port-block", "baseline", nil},
		{"stop-relay", "check", nil},
	} {
		it := &Item{Item: baseline.Item{CaseID: "M20", Variant: tc.variant, Query: true}, Purpose: runjson.Purpose(tc.purpose)}
		su, err := setupOf(it, topology.G0b(), testCall)
		if err != nil || !slices.Equal(su.netem, tc.want) {
			t.Errorf("%s %s: netem %+v, %v; want %+v", tc.variant, tc.purpose, su.netem, err, tc.want)
		}
	}
	if _, err := setupOf(&Item{Item: baseline.Item{CaseID: "M01"}, Purpose: "robustness"}, topology.G0b(), testCall); err == nil {
		t.Errorf("a robustness run of M01 has no error")
	}
}

// tcLab answers the netem commands on the fake lab host: a tap shows a
// noqueue root, or its root in other, until an htb root is added and
// after the root is deleted. fail makes the command it names fail, and
// stuck keeps a deleted root.
type tcLab struct {
	attached map[string]bool
	other    map[string]string
	fail     string
	stuck    bool
}

func newTCLab(t *testing.T) (*tcLab, *labFake) {
	l := &tcLab{attached: map[string]bool{}}
	f := newLabFake(t)
	f.answer = l.answer
	return l, f
}

func (l *tcLab) answer(where string, argv []string) (string, error, bool) {
	cmd := strings.Join(argv, " ")
	if where != "" || !strings.HasPrefix(cmd, "sudo -n -- tc ") {
		return "", nil, false
	}
	if cmd == l.fail {
		return "", errors.New("RTNETLINK answers: Invalid argument"), true
	}
	tap := argv[slices.Index(argv, "dev")+1]
	switch {
	case strings.Contains(cmd, " qdisc show ") && l.attached[tap]:
		return `[{"kind":"htb","handle":"1:","root":true},{"kind":"netem","handle":"20:","parent":"1:2"}]`, nil, true
	case strings.Contains(cmd, " qdisc show ") && l.other[tap] != "":
		return `[{"kind":"` + l.other[tap] + `","handle":"0:","root":true}]`, nil, true
	case strings.Contains(cmd, " qdisc show "):
		return `[{"kind":"noqueue","handle":"0:","root":true}]`, nil, true
	case strings.Contains(cmd, " filter show "):
		return `[]`, nil, true
	case strings.HasSuffix(cmd, " root handle 1: htb"):
		l.attached[tap] = true
	case strings.HasSuffix(cmd, " del dev "+tap+" root"):
		l.attached[tap] = l.stuck
	}
	return "", nil, true
}

func stopRelayTaps(t *testing.T) []netemTap {
	su, err := setupOf(&Item{Item: baseline.Item{CaseID: "M20", Variant: "stop-relay"}, Purpose: "robustness"}, topology.G0b(), testCall)
	if err != nil {
		t.Fatal(err)
	}
	return su.netem
}

func TestNetemStartStop(t *testing.T) {
	l, f := newTCLab(t)
	d, dir := testDeps(t, f), t.TempDir()
	taps := stopRelayTaps(t)
	n, why, err := startNetem(t.Context(), d, dir, taps)
	if err != nil || len(why) > 0 || n == nil {
		t.Fatalf("startNetem = %v, %q, %v", n, why, err)
	}
	var want []string
	for _, tp := range taps {
		for _, c := range lab.NetemAdd(tp.Tap, tp.Src, tp.Dst, tp.Port) {
			want = append(want, ": sudo -n -- "+strings.Join(c, " "))
		}
	}
	if got := f.called(" add "); !slices.Equal(got, want) {
		t.Errorf("tc adds\n%q\nwant\n%q", got, want)
	}
	if err := n.Stop(t.Context()); err != nil || l.attached["lm-ua-1"] || l.attached["lm-ua-2"] {
		t.Errorf("Stop = %v, attached %v", err, l.attached)
	}
	var reads []tcRead
	b, err := os.ReadFile(filepath.Join(dir, tcQdiscFile))
	if err == nil {
		err = json.Unmarshal(b, &reads)
	}
	var stages []string
	for _, r := range reads {
		stages = append(stages, r.Stage+" "+r.Tap)
		if r.Error != "" || len(r.Qdisc) == 0 || len(r.Filter) == 0 {
			t.Errorf("read %+v", r)
		}
	}
	wantStages := []string{"before lm-ua-2", "before lm-ua-1", "attached lm-ua-2", "attached lm-ua-1",
		"after-run lm-ua-2", "after-run lm-ua-1", "removed lm-ua-2", "removed lm-ua-1"}
	if err != nil || !slices.Equal(stages, wantStages) {
		t.Errorf("tc-qdisc.json stages %q, %v; want %q", stages, err, wantStages)
	}
}

// A ua tap with an htb root left over keeps every run from starting.
func TestNetemLeftover(t *testing.T) {
	l, f := newTCLab(t)
	l.attached["lm-ua-1"], l.other = true, map[string]string{"lm-ua-2": "fq_codel"}
	n, why, err := startNetem(t.Context(), testDeps(t, f), t.TempDir(), nil)
	want := []string{"precondition/netem: lm-ua-1 has a htb root qdisc, not noqueue", "precondition/netem: lm-ua-2 has a fq_codel root qdisc, not noqueue"}
	if err != nil || n != nil || !slices.Equal(why, want) {
		t.Errorf("startNetem = %v, %q, %v; want %q", n, why, err, want)
	}
	if got := f.called(" add "); len(got) > 0 {
		t.Errorf("added %q", got)
	}
}

// A run that fails part way removes what it put on, and Stop fails when a
// root stays.
func TestNetemFails(t *testing.T) {
	l, f := newTCLab(t)
	taps := stopRelayTaps(t)
	l.fail = "sudo -n -- " + strings.Join(lab.NetemAdd(taps[1].Tap, taps[1].Src, taps[1].Dst, taps[1].Port)[2], " ")
	n, _, err := startNetem(t.Context(), testDeps(t, f), t.TempDir(), taps)
	if err == nil || n == nil || len(n.taps) != 2 {
		t.Fatalf("startNetem = %+v, %v; want both taps to remove and an error", n, err)
	}
	if err := n.Stop(t.Context()); err != nil || l.attached["lm-ua-1"] || l.attached["lm-ua-2"] {
		t.Errorf("Stop = %v, attached %v", err, l.attached)
	}
	l, f = newTCLab(t)
	l.stuck = true
	n, _, err = startNetem(t.Context(), testDeps(t, f), t.TempDir(), taps[:1])
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(t.Context()); err == nil || !strings.Contains(err.Error(), "lm-ua-2 still has a htb root qdisc") {
		t.Errorf("Stop of a stuck root = %v", err)
	}
	// A failed read still gives a run with taps a netem, with none on,
	// which keeps its records.
	l, f = newTCLab(t)
	l.fail = "sudo -n -- tc -s -j qdisc show dev lm-ua-1"
	dir := t.TempDir()
	if n, _, err = startNetem(t.Context(), testDeps(t, f), dir, taps); err == nil || n == nil || len(n.taps) != 0 {
		t.Fatalf("startNetem after a failed read = %+v, %v", n, err)
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, tcQdiscFile)); err != nil || string(b) != "[]\n" {
		t.Errorf("tc-qdisc.json %q, %v; want no reads", b, err)
	}
}
