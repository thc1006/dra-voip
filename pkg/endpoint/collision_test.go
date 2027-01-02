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
	"fmt"
	"net/netip"
	"slices"
	"testing"
)

// labBlock is a dra block of realm lab.
func labBlock(local, advertised string, first, last, gate, backend uint16, set int32) Block {
	ip := netip.MustParseAddr(local)
	return Block{
		Realm:         "lab",
		LocalIP:       ip,
		AdvertisedIP:  netip.MustParseAddr(advertised),
		MediaFirst:    first,
		MediaLast:     last,
		GateIngress:   Listener{Transport: "UDP", BindIP: ip, Port: gate},
		RelayBackend:  Listener{Transport: "TCP", BindIP: loopback, Port: backend},
		KamailioSetID: set,
		Authority:     AuthorityDRA,
	}
}

// baseLab returns the lab blocks of vectors.tsv on worker-a and worker-b,
// and the host listeners of both nodes, worker-a's metrics first.
func baseLab(t *testing.T) ([]Placed, []HostListener) {
	rows := readTable(t, "vectors.tsv", 11)
	var blocks []Placed
	for _, id := range []string{"lab-a-1", "lab-a-2", "lab-b-1", "lab-b-2", "b01-a-1", "b01-a-2", "b01-b-1", "b01-b-2"} {
		node := "worker-" + id[len(id)-3:len(id)-2] // lab-b-1 is on worker-b
		blocks = append(blocks, Placed{Node: node, Name: id, Block: vectorBlock(t, rows[id])})
	}
	host := []HostListener{metrics("TCP", "10.78.0.11", 9400),
		{Node: "worker-b", Name: "metrics", Transport: "TCP", BindIP: netip.MustParseAddr("10.78.0.12"), Port: 9400}}
	host = append(host, NodeHostListeners("worker-a")...)
	return blocks, append(host, NodeHostListeners("worker-b")...)
}

// metrics is a metrics listener of worker-a.
func metrics(transport, ip string, port uint16) HostListener {
	return HostListener{Node: "worker-a", Name: "metrics", Transport: transport, BindIP: netip.MustParseAddr(ip), Port: port}
}

// check returns the collisions of the block named subject, or of every
// block in use for "all", with the others.
func check(blocks []Placed, host []HostListener, subject string) []Collision {
	var cs []Collision
	for i, p := range blocks {
		if subject == "all" && !p.Retired || p.Name == subject {
			cs = append(cs, Collisions(slices.Delete(slices.Clone(blocks), i, i+1), host, p)...)
		}
	}
	return cs
}

func verdict(cs []Collision) string {
	if len(cs) == 0 {
		return "accept"
	}
	return "reject"
}

func TestParseReport(t *testing.T) {
	const uuid = "6f1c2a4e-9b3d-4e8a-a1f0-2c5d7e9b0a13"
	for _, msg := range []string{EnrollReport("lab.10.77.0.11", uuid, 3), ReenrollReport("lab.10.77.0.11", uuid, 3)} {
		r, u, i, ok := ParseReport(msg)
		if !ok || r != "lab.10.77.0.11" || u != uuid || i != 3 {
			t.Errorf("ParseReport(%q) = %q, %q, %d, %t; want lab.10.77.0.11, %s, 3, true", msg, r, u, i, ok, uuid)
		}
		for _, other := range []string{msg + " now", msg[1:], ""} {
			if _, _, _, ok := ParseReport(other); ok {
				t.Errorf("ParseReport(%q) is ok, want not", other)
			}
		}
	}
}

// TestCollisionsAgreed adds a block to the lab and checks subject.
func TestCollisionsAgreed(t *testing.T) {
	a, a31, b32 := "10.77.0.11", "10.77.0.31", "10.77.0.32"
	add := func(b Block) *Placed { return &Placed{Node: "worker-a", Name: "new", Block: b} }
	addB := func(b Block) *Placed { return &Placed{Node: "worker-b", Name: "new", Block: b} }
	adjacent := add(labBlock(a, a, 20512, 20515, 25003, 26003, 23))
	otherRealm := labBlock(b32, a, 20000, 20003, 25003, 26003, 22)
	otherRealm.Realm = "other"
	baseline := labBlock(a, a, 20000, 20255, 25103, 26103, 15)
	baseline.Authority = AuthorityBaseline
	golden := readTable(t, "vectors.golden", 4)
	for _, tc := range []struct {
		name, subject string
		add           *Placed
		want          Rule
	}{
		{"lab", "all", nil, ""},
		{"other-node-media-overlap", "new", addB(labBlock(b32, a, 20510, 20513, 25003, 26003, 21)), RulePublicTuple},
		{"other-node-media-adjacent", "new", addB(labBlock(b32, a, 20512, 20515, 25003, 26003, 21)), ""},
		{"other-realm-media-overlap", "new", addB(otherRealm), ""},
		{"same-ip-media-overlap", "new", add(labBlock(a, a, 20510, 20513, 25003, 26003, 23)), RuleBindTuple},
		{"same-ip-media-adjacent", "new", adjacent, ""},
		{"same-ip-media-adjacent", "lab-a-1", adjacent, ""},
		{"same-ip-media-adjacent", "lab-a-2", adjacent, ""},
		{"other-ip-same-backend", "new", add(labBlock(a31, a31, 20000, 20003, 25001, 26001, 24)), RuleBindTuple},
		{"other-ip-other-backend", "new", add(labBlock(a31, a31, 20000, 20003, 25001, 26003, 24)), ""},
		{"gate-on-media-first", "new", add(labBlock(a, a, 22000, 22003, 20000, 26003, 25)), RuleBindTuple},
		{"gate-on-media-last", "new", add(labBlock(a, a, 22000, 22003, 20255, 26003, 25)), RuleBindTuple},
		{"gate-past-media", "new", add(labBlock(a, a, 22000, 22003, 20512, 26003, 25)), ""},
		{"gate-in-own-media", "new", add(labBlock(a, a, 22000, 22003, 22001, 26003, 25)), RuleBindTuple},
		{"copy-of-block", "new", add(labBlock(a, a, 20000, 20255, 25001, 26001, 1)), RuleBindTuple},
		{"baseline-on-dra-media", "new", add(baseline), RuleBindTuple},
	} {
		blocks, host := baseLab(t)
		if tc.add != nil {
			blocks = append(blocks, *tc.add)
		}
		got := planCheck(blocks, host, labFacts(), tc.subject)
		t.Logf("verdict %s %s %s", tc.name, tc.subject, verdict(got))
		if tc.want == "" && len(got) > 0 || tc.want != "" && !slices.ContainsFunc(got, func(c Collision) bool { return c.Rule == tc.want }) {
			t.Errorf("%s: %s: %v, want rule %q", tc.name, tc.subject, got, tc.want)
		}
		// An added block leaves the published names of the others.
		if tc.add != nil && tc.subject != "new" {
			i := slices.IndexFunc(blocks, func(p Placed) bool { return p.Name == tc.subject })
			if got, want := DeviceName(blocks[i].Block), golden[tc.subject][3]; got != want {
				t.Errorf("%s: %s is named %s, want %s", tc.name, tc.subject, got, want)
			}
		}
	}
}

// TestWildcardMetrics replaces the metrics listener of one node.
func TestWildcardMetrics(t *testing.T) {
	bind := func(subject, field, other string) []Collision {
		return []Collision{{Rule: RuleBindTuple, Subject: subject, Field: field, Other: other}}
	}
	onB := metrics("TCP", "0.0.0.0", 26001)
	onB.Node = "worker-b"
	for _, tc := range []struct {
		name    string
		metrics HostListener
		subject string
		want    []Collision
	}{
		{"metrics-v4-wildcard-on-backend", metrics("TCP", "0.0.0.0", 26001), "lab-a-1", bind("lab-a-1", "relayBackend", "metrics TCP 0.0.0.0:26001")},
		{"metrics-v6-wildcard-on-backend", metrics("TCP", "::", 26002), "lab-a-2", bind("lab-a-2", "relayBackend", "metrics TCP [::]:26002")},
		{"metrics-other-ip", metrics("TCP", "10.78.0.11", 26001), "lab-a-1", nil},
		{"metrics-other-transport", metrics("UDP", "0.0.0.0", 26001), "lab-a-1", nil},
		{"metrics-wildcard-on-gate", metrics("UDP", "0.0.0.0", 25001), "lab-a-1", bind("lab-a-1", "gateIngress", "metrics UDP 0.0.0.0:25001")},
		{"metrics-v4-mapped-on-backend", metrics("TCP", "::ffff:127.0.0.1", 26001), "lab-a-1", bind("lab-a-1", "relayBackend", "metrics TCP [::ffff:127.0.0.1]:26001")},
		{"metrics-other-node", onB, "lab-a-1", nil},
		{"metrics-other-node", onB, "lab-b-1", bind("lab-b-1", "relayBackend", "metrics TCP 0.0.0.0:26001")},
	} {
		blocks, host := baseLab(t)
		host[slices.IndexFunc(host, func(h HostListener) bool { return h.Node == tc.metrics.Node })] = tc.metrics
		got := planCheck(blocks, host, labFacts(), tc.subject)
		t.Logf("verdict %s %s %s", tc.name, tc.subject, verdict(got))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReadyzPortReserved(t *testing.T) {
	want := []HostListener{{Node: "worker-a", Name: "dra-voip-node /readyz", Transport: "TCP", BindIP: loopback, Port: 9440}}
	if got := NodeHostListeners("worker-a"); !slices.Equal(got, want) || NodeReadyzPort != 9440 {
		t.Errorf("NodeHostListeners = %v, want %v", got, want)
	}
	readyz := Collision{Rule: RuleBindTuple, Subject: "new", Field: "relayBackend", Other: "dra-voip-node /readyz TCP 127.0.0.1:9440"}
	for _, tc := range []struct {
		gate, backend uint16
		want          []Collision
	}{
		{25003, 9440, []Collision{readyz}},
		{25003, 9441, nil},
		{9440, 26003, nil},
	} {
		blocks, host := baseLab(t)
		cand := Placed{Node: "worker-a", Name: "new", Block: labBlock("10.77.0.11", "10.77.0.11", 22000, 22003, tc.gate, tc.backend, 25)}
		if got := Collisions(blocks, host, cand); !slices.Equal(got, tc.want) {
			t.Errorf("gate %d, backend %d: %v, want %v", tc.gate, tc.backend, got, tc.want)
		}
	}
}

// TestMediaBindsLocalIP: media binds localIP, whatever advertisedIP is.
func TestMediaBindsLocalIP(t *testing.T) {
	blocks, host := baseLab(t)
	cand := Placed{Node: "worker-a", Name: "new", Block: labBlock("10.77.0.11", "192.0.2.11", 20000, 20003, 25003, 26003, 40)}
	want := []Collision{{Rule: RuleBindTuple, Subject: "new", Field: "media", Other: "lab-a-1 media"}}
	if got := Collisions(blocks, host, cand); !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// TestBackendNotPublic: the relay backend, TCP on 127.0.0.1, is never part
// of a public tuple, even on a port in another node's media range.
func TestBackendNotPublic(t *testing.T) {
	blocks, host := baseLab(t)
	cand := Placed{Node: "worker-b", Name: "new", Block: labBlock("10.77.0.32", "10.77.0.11", 22000, 22003, 25003, 20001, 35)}
	if got := Collisions(blocks, host, cand); len(got) > 0 {
		t.Errorf("%v, want none", got)
	}
}

// retire marks the block named name as retired with the given clean.
func retire(blocks []Placed, name string, clean *bool) {
	i := slices.IndexFunc(blocks, func(p Placed) bool { return p.Name == name })
	blocks[i].Retired, blocks[i].Clean = true, clean
}

// TestRetirementAgreed retires lab-a-2 if clean is set, adds a block, then
// adds many blocks to the record of lab and 10.77.0.31.
func TestRetirementAgreed(t *testing.T) {
	a, b := "10.77.0.11", "10.77.0.12"
	add := func(node, ip string, first, last, gate, backend uint16, set int32) *Placed {
		return &Placed{Node: node, Name: "new", Block: labBlock(ip, ip, first, last, gate, backend, set)}
	}
	otherRealm := add("worker-a", "10.77.0.31", 6000, 6003, 6004, 6500, 99)
	otherRealm.Block.Realm = "other"
	for _, tc := range []struct {
		name, subject string
		clean         *bool
		add           *Placed
		many          int
		want          Rule
	}{
		{"set-id-same-node", "new", nil, add("worker-a", a, 22000, 22003, 25003, 26003, 1), 0, RuleSetIDReuse},
		{"set-id-other-node", "new", nil, add("worker-b", b, 22000, 22003, 25003, 26003, 1), 0, RuleSetIDReuse},
		{"record-of-257", "new", nil, nil, 257, RuleMaxBlocks},
		{"record-of-256", "new", nil, nil, 256, ""},
		{"record-of-256-beside-other-realm", "new", nil, otherRealm, 256, ""},
		{"retired-gate", "new", new(true), add("worker-a", a, 22000, 22003, 25002, 26003, 26), 0, RuleGateReuse},
		{"retired-set-id", "new", new(true), add("worker-a", a, 22000, 22003, 25003, 26003, 2), 0, RuleSetIDReuse},
		{"retired-clean-media", "new", new(true), add("worker-a", a, 20256, 20511, 25003, 26003, 27), 0, ""},
		{"retired-unclean-media", "new", new(false), add("worker-a", a, 20256, 20511, 25003, 26003, 27), 0, RuleRetiredUnclean},
		{"retired-clean-backend", "new", new(true), add("worker-a", a, 22000, 22003, 25003, 26002, 28), 0, ""},
		{"retired-clean-media-part", "new", new(true), add("worker-a", a, 20500, 20515, 25003, 26003, 29), 0, ""},
		{"retire", "all", new(true), nil, 0, ""},
		{"retire", "lab-a-1", new(true), nil, 0, ""},
	} {
		blocks, host := baseLab(t)
		if tc.clean != nil {
			retire(blocks, "lab-a-2", tc.clean)
		}
		if tc.add != nil {
			blocks = append(blocks, *tc.add)
		}
		var got []Collision
		for i := range tc.many {
			p := add("worker-a", "10.77.0.31", uint16(2000+4*i), uint16(2003+4*i), uint16(4000+i), uint16(5000+i), int32(100+i))
			got = append(got, Collisions(blocks, host, *p)...)
			got = append(got, HostCollisions(p.Name, p.Block, labFacts()[p.Node])...)
			blocks = append(blocks, *p)
		}
		if tc.many == 0 {
			got = planCheck(blocks, host, labFacts(), tc.subject)
		}
		t.Logf("verdict %s %s %s", tc.name, tc.subject, verdict(got))
		if tc.want == "" && len(got) > 0 || tc.want != "" && !slices.ContainsFunc(got, func(c Collision) bool { return c.Rule == tc.want }) {
			t.Errorf("%s: %s: %v, want rule %q", tc.name, tc.subject, got, tc.want)
		}
		if tc.want == RuleMaxBlocks && fmt.Sprint(got) != "[maxBlocks: new with lab.10.77.0.31]" {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// TestMaxBlocksCountsRetired: retired entries stay in the record and count.
func TestMaxBlocksCountsRetired(t *testing.T) {
	blocks, host := baseLab(t)
	for i := range MaxBlocks {
		b := labBlock("10.77.0.31", "10.77.0.31", uint16(2000+4*i), uint16(2003+4*i), uint16(4000+i), uint16(5000+i), int32(100+i))
		blocks = append(blocks, Placed{Node: "worker-a", Name: fmt.Sprint("b", i), Block: b})
	}
	retire(blocks, "b0", new(true))
	cand := Placed{Node: "worker-a", Name: "new", Block: labBlock("10.77.0.31", "10.77.0.31", 6000, 6003, 6004, 6500, 99)}
	if got := fmt.Sprint(Collisions(blocks, host, cand)); got != "[maxBlocks: new with lab.10.77.0.31]" {
		t.Errorf("%s, want maxBlocks", got)
	}
}

// TestGateStaysTaken: a clean retirement of lab-a-2 frees its media but not
// its gate, and no node takes a gate URL in use.
func TestGateStaysTaken(t *testing.T) {
	for _, tc := range []struct {
		node              string
		first, last, gate uint16
		want              []string
	}{
		{"worker-a", 25000, 25003, 25005, []string{"bindTuple: media: new with lab-a-1 gateIngress", "gateReuse: media: new with lab-a-2 gateIngress"}},
		{"worker-a", 22000, 22003, 25002, []string{"gateReuse: gateIngress: new with lab-a-2 gateIngress"}},
		{"worker-b", 22000, 22003, 25001, []string{"gateReuse: gateIngress: new with lab-a-1 gateIngress"}},
		{"worker-b", 22000, 22003, 25002, []string{"gateReuse: gateIngress: new with lab-a-2 gateIngress"}},
	} {
		blocks, host := baseLab(t)
		retire(blocks, "lab-a-2", new(true))
		cand := Placed{Node: tc.node, Name: "new", Block: labBlock("10.77.0.11", "10.77.0.11", tc.first, tc.last, tc.gate, 26003, 30)}
		var got []string
		for _, c := range Collisions(blocks, host, cand) {
			got = append(got, c.String())
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s, media %d to %d, gate %d: %q, want %q", tc.node, tc.first, tc.last, tc.gate, got, tc.want)
		}
	}
}

// TestPublicTupleApproved: media of blocks with the same realm and
// advertisedIP never overlap, on one node or two, unless one retired clean;
// a gate port is not part of the public tuple.
func TestPublicTupleApproved(t *testing.T) {
	a, a31, b32 := "10.77.0.11", "10.77.0.31", "10.77.0.32"
	for _, tc := range []struct {
		name, node, local string
		first, last, gate uint16
		clean             *bool
		want              []string
	}{
		{"same-node-other-ip", "worker-a", a31, 20000, 20003, 25003, nil, []string{"publicTuple: media: new with lab-a-1 media"}},
		{"same-node-retired-clean", "worker-a", a31, 20256, 20511, 25003, new(true), nil},
		{"same-node-retired-unclean", "worker-a", a31, 20256, 20511, 25003, new(false), []string{"retiredUnclean: media: new with lab-a-2 media"}},
		{"gate-in-media-other-ip", "worker-a", a31, 22000, 22003, 20000, nil, nil},
		{"gate-in-media-other-node", "worker-b", b32, 22000, 22003, 20000, nil, nil},
		{"media-on-gates-other-node", "worker-b", b32, 25000, 25003, 22000, nil, nil},
		{"gate-in-media-same-ip", "worker-a", a, 22000, 22003, 20000, nil, []string{"bindTuple: gateIngress: new with lab-a-1 media"}},
	} {
		blocks, host := baseLab(t)
		if tc.clean != nil {
			retire(blocks, "lab-a-2", tc.clean)
		}
		cs := Collisions(blocks, host, Placed{Node: tc.node, Name: "new", Block: labBlock(tc.local, a, tc.first, tc.last, tc.gate, 26003, 34)})
		t.Logf("verdict %s new %s", tc.name, verdict(cs))
		var got []string
		for _, c := range cs {
			got = append(got, c.String())
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRetiredWithoutStatus: a retirement that the record's status does not
// list yet counts as not clean.
func TestRetiredWithoutStatus(t *testing.T) {
	a := "10.77.0.11"
	for _, tc := range []struct {
		name string
		b    Block
		want []string
	}{
		{"retired-without-status", labBlock(a, a, 20256, 20511, 25003, 26003, 27), []string{"retiredUnclean: media: new with lab-a-2 media"}},
		{"backend-retired-without-status", labBlock(a, a, 22000, 22003, 25003, 26002, 27), []string{"retiredUnclean: relayBackend: new with lab-a-2 relayBackend"}},
	} {
		blocks, host := baseLab(t)
		retire(blocks, "lab-a-2", nil)
		cs := Collisions(blocks, host, Placed{Node: "worker-a", Name: "new", Block: tc.b})
		t.Logf("verdict %s new %s", tc.name, verdict(cs))
		var got []string
		for _, c := range cs {
			got = append(got, c.String())
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
