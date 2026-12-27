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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/lab"
)

var n01 = &Item{Item: baseline.Item{CaseID: "N01", Variant: "preserve"}}

// The NAT is up before the captures start and its state is kept once the
// call has ended; a NAT that does not start stops the run.
func TestStepsNAT(t *testing.T) {
	o := &fakeOps{g2: true}
	runFakeItem(t, o, n01)
	var got []string
	for _, s := range o.steps {
		if slices.Contains([]string{"push", "startNAT", "startCaptures", "call", "saveNAT call", "pull"}, s) {
			got = append(got, s)
		}
	}
	if want := []string{"push", "startNAT", "startCaptures", "call", "saveNAT call", "pull"}; !slices.Equal(got, want) {
		t.Errorf("steps %q, want %q", got, want)
	}
	o = &fakeOps{g2: true, fail: map[string]error{"startNAT": errors.New("no namespace")}}
	s, _ := runFakeItem(t, o, n01)
	if slices.Contains(o.steps, "startCaptures") || !slices.Contains(o.steps, "teardown") || !strings.Contains(strings.Join(s.Gates.NotStarted, " "), "nat: no namespace") {
		t.Errorf("without a NAT: steps %q, not started %q", o.steps, s.Gates.NotStarted)
	}
	o = &fakeOps{g2: true}
	if runFakeItem(t, o, nil); slices.Contains(o.steps, "startNAT") {
		t.Errorf("M01's steps %q start a NAT", o.steps)
	}
}

// startNAT makes the namespace on ua-1 and keeps the NAT's ruleset and
// conntrack table; the teardown removes them after ua-a's container.
func TestStartNAT(t *testing.T) {
	flow := "ipv4     2 udp      17 117 src=10.77.1.21 dst=10.77.0.11 sport=4000 dport=20002 src=10.77.0.11 dst=10.77.0.21 sport=20002 dport=4000 [ASSURED] mark=0 zone=0 use=2\n"
	up := false
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		if where != "ua-1" || argv[0] != "sudo" {
			return "", nil, argv[0] == "sh" || strings.Contains(strings.Join(argv, " "), "kubectl")
		}
		switch cmd := strings.Join(argv[2:], " "); {
		case strings.HasPrefix(cmd, "ip netns add"):
			up = true
		case strings.HasPrefix(cmd, "ip netns delete"):
			up = false
		case cmd == "ip netns list" && up:
			return lab.UANatNetns + "\n", nil, true
		case cmd == "nft list table ip dravoip_nat":
			return "table ip dravoip_nat {\n}\n", nil, true
		case cmd == "cat /proc/net/nf_conntrack":
			return flow, nil, true
		}
		return "", nil, true
	}
	d := testDeps(t, f)
	d.G2 = true
	rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: n01}
	if err := (labOps{d}).startNAT(t.Context(), rc); err != nil || !up {
		t.Fatalf("startNAT: %v, namespace %v", err, up)
	}
	for name, want := range map[string]string{"ruleset-setup.txt": "table ip dravoip_nat {\n}\n", "conntrack-setup.txt": flow} {
		if b, err := os.ReadFile(filepath.Join(rc.Dir, "nat", name)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v; want %q", name, b, err, want)
		}
	}
	flow = "ipv4     2 udp      17 x src=10.77.1.21\n"
	if err := (labOps{d}).saveNAT(t.Context(), rc, "call"); err == nil || !strings.Contains(err.Error(), "the NAT's conntrack") {
		t.Errorf("a bad conntrack line: %v, want an error", err)
	}
	f.calls = nil
	_, _ = labOps{d}.teardown(context.Background(), rc)
	rm := slices.IndexFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "ua-1: ") && strings.Contains(c, "podman") && strings.Contains(c, "dravoip-g0b-ua-a")
	})
	del := slices.IndexFunc(f.calls, func(c string) bool { return strings.Contains(c, "ip netns delete") })
	if up || rm < 0 || del < rm {
		t.Errorf("after the teardown: namespace %v, commands %q; want it removed after ua-a's container", up, f.calls)
	}
}
