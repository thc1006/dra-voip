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

package endpoint

import (
	"net/netip"
	"slices"
	"testing"
)

// labFacts returns what the planner knows of the lab's two nodes.
func labFacts() map[string]NodeFacts {
	facts := map[string]NodeFacts{}
	for node, n := range map[string]string{"worker-a": "1", "worker-b": "2"} {
		nodePort := DefaultNodePortRange
		facts[node] = NodeFacts{
			NodePort:  &nodePort,
			Ephemeral: PortRange{32768, 60999},
			Addresses: []netip.Addr{netip.MustParseAddr("10.77.0.1" + n), netip.MustParseAddr("10.77.0.3" + n), netip.MustParseAddr("10.78.0.1" + n)},
		}
	}
	return facts
}

// planCheck returns what check does and the host collisions of subject.
func planCheck(blocks []Placed, host []HostListener, facts map[string]NodeFacts, subject string) []Collision {
	cs := check(blocks, host, subject)
	for _, p := range blocks {
		if p.Name == subject {
			cs = append(cs, HostCollisions(p.Name, p.Block, facts[p.Node])...)
		}
	}
	return cs
}

// TestHostRangesAgreed changes worker-a's facts, adds a block to it and
// checks subject.
func TestHostRangesAgreed(t *testing.T) {
	a := "10.77.0.11"
	add := func(first, last, gate, backend uint16, set int32) *Placed {
		return &Placed{Node: "worker-a", Name: "new", Block: labBlock(a, a, first, last, gate, backend, set)}
	}
	nodePort := func(f *NodeFacts) { f.NodePort = &PortRange{30000, 30100} }
	ephemeral := func(first uint16) func(*NodeFacts) { return func(f *NodeFacts) { f.Ephemeral.First = first } }
	reserved := func(port uint16) func(*NodeFacts) {
		return func(f *NodeFacts) { f.Reserved = []PortRange{{port, port}} }
	}
	for _, tc := range []struct {
		name, subject string
		set           func(*NodeFacts)
		add           *Placed
		want          Rule
	}{
		{"media-before-node-ports", "new", nil, add(29996, 29999, 25003, 26003, 31), ""},
		{"media-into-node-ports", "new", nil, add(29998, 30001, 25003, 26003, 31), RuleHostRange},
		{"media-at-end-of-node-ports", "new", nil, add(32764, 32767, 25003, 26003, 31), RuleHostRange},
		{"gate-at-start-of-node-ports", "new", nil, add(22000, 22003, 30000, 26003, 31), RuleHostRange},
		{"backend-at-end-of-node-ports", "new", nil, add(22000, 22003, 25003, 32767, 31), RuleHostRange},
		{"media-past-given-node-ports", "new", nodePort, add(30200, 30203, 25003, 26003, 32), ""},
		{"media-at-start-of-ephemeral", "new", nodePort, add(32768, 32771, 25003, 26003, 32), RuleHostRange},
		{"media-before-ephemeral", "new", nodePort, add(32764, 32767, 25003, 26003, 32), ""},
		{"ephemeral-from-20000", "lab-a-1", ephemeral(20000), nil, RuleHostRange},
		{"ephemeral-from-20000", "lab-a-2", ephemeral(20000), nil, RuleHostRange},
		{"ephemeral-from-20000", "b01-a-1", ephemeral(20000), nil, RuleHostRange},
		{"ephemeral-from-20000", "b01-a-2", ephemeral(20000), nil, RuleHostRange},
		{"ephemeral-from-20000", "lab-b-1", ephemeral(20000), nil, ""},
		{"ephemeral-from-26103", "b01-a-2", ephemeral(26103), nil, ""},
		{"ephemeral-from-26103", "lab-a-1", ephemeral(26103), nil, ""},
		{"ephemeral-from-26102", "b01-a-2", ephemeral(26102), nil, RuleHostRange},
		{"ephemeral-from-26102", "b01-a-1", ephemeral(26102), nil, ""},
		{"reserved-26001", "lab-a-1", reserved(26001), nil, RuleHostRange},
		{"reserved-26001", "lab-a-2", reserved(26001), nil, ""},
		{"reserved-20255", "lab-a-1", reserved(20255), nil, RuleHostRange},
		{"reserved-20255", "lab-a-2", reserved(20255), nil, ""},
		{"reserved-20512", "lab-a-1", reserved(20512), nil, ""},
		{"reserved-20512", "lab-a-2", reserved(20512), nil, ""},
	} {
		blocks, host := baseLab(t)
		facts := labFacts()
		if tc.set != nil {
			f := facts["worker-a"]
			tc.set(&f)
			facts["worker-a"] = f
		}
		if tc.add != nil {
			blocks = append(blocks, *tc.add)
		}
		got := planCheck(blocks, host, facts, tc.subject)
		t.Logf("verdict %s %s %s", tc.name, tc.subject, verdict(got))
		if tc.want == "" && len(got) > 0 || tc.want != "" && !slices.ContainsFunc(got, func(c Collision) bool { return c.Rule == tc.want }) {
			t.Errorf("%s: %s: %v, want rule %q", tc.name, tc.subject, got, tc.want)
		}
	}
}

// TestHostRangeNames checks that a collision names the field and the range.
func TestHostRangeNames(t *testing.T) {
	f := labFacts()["worker-a"]
	f.Ephemeral.First = 32766
	f.Reserved = []PortRange{{26001, 26001}}
	want := []string{
		"hostRange: media: lab-a-1 with ip_local_port_range 32766-60999",
		"hostRange: media: lab-a-1 with service-node-port-range 30000-32767",
		"hostRange: relayBackend: lab-a-1 with ip_local_reserved_ports 26001-26001",
	}
	var got []string
	for _, c := range HostCollisions("lab-a-1", labBlock("10.77.0.11", "10.77.0.11", 32764, 32767, 25001, 26001, 1), f) {
		got = append(got, c.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestLocalIPAbsent(t *testing.T) {
	blocks, host := baseLab(t)
	ip := "10.77.0.99"
	blocks = append(blocks, Placed{Node: "worker-a", Name: "new", Block: labBlock(ip, ip, 20000, 20003, 25001, 26003, 33)})
	got := planCheck(blocks, host, labFacts(), "new")
	t.Logf("verdict local-ip-absent new %s", verdict(got))
	if want := []Collision{{Rule: RuleLocalIPAbsent, Subject: "new", Field: "localIP", Other: "node addresses"}}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	// The advertisedIP need not be on the node.
	b := labBlock("10.77.0.11", "192.0.2.11", 20000, 20255, 25001, 26001, 1)
	if got := HostCollisions("lab-a-1", b, labFacts()["worker-a"]); len(got) > 0 {
		t.Errorf("advertisedIP 192.0.2.11: %v, want none", got)
	}
}
