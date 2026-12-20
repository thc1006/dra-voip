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

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// entry is a valid block on 10.89.0.3 with media first to last, advertised
// as adv and named after its content.
func entry(t *testing.T, adv string, first, last int64) v1alpha1.BlockEntry {
	t.Helper()
	return entryOn(t, adv, first, last, 25001, 26001)
}

// entryOn is entry with gateIngress and relayBackend on the ports given.
func entryOn(t *testing.T, adv string, first, last int64, gatePort, backendPort int64) v1alpha1.BlockEntry {
	t.Helper()
	gate := endpoint.RawListener{Transport: "UDP", BindIP: "10.89.0.3", Port: gatePort}
	backend := endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: backendPort}
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: "demo", LocalIP: "10.89.0.3", AdvertisedIP: adv, MediaFirst: first, MediaLast: last,
		GateIngress: gate, RelayBackend: backend, KamailioSetID: 1, Authority: string(endpoint.AuthorityDRA)})
	if err != nil {
		t.Fatal(err)
	}
	listener := func(l endpoint.RawListener) v1alpha1.ListenerSpec {
		return v1alpha1.ListenerSpec{Transport: l.Transport, BindIP: l.BindIP, Port: int32(l.Port)}
	}
	return v1alpha1.BlockEntry{Name: endpoint.DeviceName(b), AdvertisedIP: adv, MediaFirst: first, MediaLast: last,
		GateIngress: listener(gate), RelayBackend: listener(backend), KamailioSetID: 1, Authority: string(endpoint.AuthorityDRA)}
}

// manifests is an EndpointOwnership of localIP with blocks, owned by node
// after worker, after a Pod and an object of another kind with a block of
// the same shape.
func manifests(t *testing.T, node, localIP string, blocks ...v1alpha1.BlockEntry) string {
	t.Helper()
	eo := v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{Realm: "demo", LocalIP: localIP, Blocks: blocks,
		Owners: []v1alpha1.Owner{{NodeName: "worker"}, {NodeName: node}}}}
	eo.APIVersion, eo.Kind, eo.Name = "dra.voip/v1alpha1", "EndpointOwnership", "demo.10.89.0.3"
	other := eo
	other.APIVersion, other.Kind, other.Name = "example.com/v1", "Other", "other"
	other.Spec.Blocks = []v1alpha1.BlockEntry{entry(t, "10.89.0.3", 30000, 30003)}
	doc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return "---\n" + string(b) + "\n"
	}
	return "---\napiVersion: v1\nkind: Pod\nmetadata:\n  name: relay-1\n" + doc(other) + doc(eo)
}

func run(t *testing.T, in string) (string, error) {
	t.Helper()
	var b strings.Builder
	err := rules(&b, strings.NewReader(in), "worker")
	return b.String(), err
}

func TestRules(t *testing.T) {
	a, b := entry(t, "10.89.0.3", 20000, 20255), entry(t, "192.0.2.7", 30000, 30003)
	other := manifests(t, "worker2", "10.89.0.3", entry(t, "10.89.0.3", 40000, 40003))
	got, err := run(t, manifests(t, "worker", "10.89.0.3", a, b)+other)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`add table inet dravoip
add chain inet dravoip prerouting { type filter hook prerouting priority raw - 1; policy accept; }
add counter inet dravoip media-%[1]s
add counter inet dravoip media-%[2]s
flush chain inet dravoip prerouting
add rule inet dravoip prerouting ip daddr 10.89.0.3 udp dport 20000-20255 counter name "media-%[1]s"
add rule inet dravoip prerouting ip daddr { 10.89.0.3, 192.0.2.7 } udp dport 30000-30003 counter name "media-%[2]s"
`, a.Name, b.Name)
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestRulesRefuse(t *testing.T) {
	edit := func(f func(*v1alpha1.BlockEntry)) v1alpha1.BlockEntry {
		e := entry(t, "10.89.0.3", 20000, 20255)
		f(&e)
		return e
	}
	for _, c := range []struct {
		name, local string
		block       []v1alpha1.BlockEntry
		want        string
	}{
		{"no blocks", "", nil, "no blocks of node worker"},
		{"name that is not a device name", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.Name = `ep-x" ; flush ruleset ; "` })}, "does not match"},
		{"name of other content", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.Name = "ep-000000000000000000000000" })}, "is not the block's name"},
		{"advertisedIP not an address", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.AdvertisedIP = "10.89.0.3 }" })}, "advertisedIP"},
		{"IPv6 with a zone", "fe80::2", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.AdvertisedIP = "fe80::1%x;flush ruleset" })}, "localIP"},
		{"advertisedIP IPv6", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.AdvertisedIP = "2001:db8::1" })}, "advertisedIP"},
		{"media range reversed", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.MediaFirst, e.MediaLast = 20254, 20001 })}, "mediaLast"},
		{"media range odd", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.MediaFirst, e.MediaLast = 20001, 20003 })}, "mediaFirst"},
		{"media past 65535", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.MediaLast = 65537 })}, "mediaLast"},
		{"only a retired block", "", []v1alpha1.BlockEntry{edit(func(e *v1alpha1.BlockEntry) { e.Retired = true })}, "no blocks"},
	} {
		got, err := run(t, manifests(t, "worker", cmp.Or(c.local, "10.89.0.3"), c.block...))
		if err == nil || !strings.Contains(err.Error(), c.want) || got != "" {
			t.Errorf("%s: got %q, %v; want no output and an error with %q", c.name, got, err, c.want)
		}
	}
}

func TestAccess(t *testing.T) {
	a, b := entry(t, "10.89.0.3", 20000, 20255), entryOn(t, "192.0.2.7", 30000, 30003, 25002, 26002)
	var got strings.Builder
	in := manifests(t, "worker", "10.89.0.3", a, b) + manifests(t, "worker2", "10.89.0.3", entry(t, "10.89.0.3", 40000, 40003))
	if err := access(&got, strings.NewReader(in), "worker", "10.89.0.205"); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`add chain inet dravoip input { type filter hook input priority filter; policy accept; }
add chain inet dravoip output { type filter hook output priority filter; policy accept; }
add counter inet dravoip backend-relay
add counter inet dravoip backend-syn
add counter inet dravoip backend-listener
add counter inet dravoip gate-%[1]s
add counter inet dravoip gate-%[2]s
flush chain inet dravoip input
flush chain inet dravoip output
add rule inet dravoip input ip daddr 10.89.0.3 udp dport 25001 ip saddr 10.89.0.205 accept
add rule inet dravoip input ip daddr 10.89.0.3 udp dport 25001 counter name "gate-%[1]s" drop
add rule inet dravoip input ip daddr 10.89.0.3 udp dport 25002 ip saddr 10.89.0.205 accept
add rule inet dravoip input ip daddr 10.89.0.3 udp dport 25002 counter name "gate-%[2]s" drop
add rule inet dravoip input iif != "lo" ip daddr 127.0.0.0/8 drop
add rule inet dravoip output ip daddr 127.0.0.1 tcp dport { 26001, 26002 } meta skuid 10001 counter name "backend-relay" accept
add rule inet dravoip output ip daddr 127.0.0.1 tcp dport { 26001, 26002 } tcp flags & (syn | ack) == syn counter name "backend-syn" drop
add rule inet dravoip output ip6 daddr ::1 tcp dport { 26001, 26002 } meta skuid 10001 counter name "backend-relay" accept
add rule inet dravoip output ip6 daddr ::1 tcp dport { 26001, 26002 } tcp flags & (syn | ack) == syn counter name "backend-syn" drop
add rule inet dravoip output tcp sport { 26001, 26002 } meta skuid != 10001 counter name "backend-listener" drop
`, a.Name, b.Name)
	if got.String() != want {
		t.Errorf("got\n%s\nwant\n%s", got.String(), want)
	}
	for l := range strings.Lines(got.String()) {
		if strings.HasPrefix(l, "add rule ") && !core.MatchString(strings.TrimSuffix(l, "\n")) {
			t.Errorf("rule uses more than the core expressions: %s", l)
		}
	}
}

func TestAccessRefuse(t *testing.T) {
	in := manifests(t, "worker", "10.89.0.3", entry(t, "10.89.0.3", 20000, 20255))
	for _, c := range []struct{ name, kamailio, in, want string }{
		{"Kamailio not an address", "10.89.0.205 accept", in, "not an IPv4 address"},
		{"Kamailio on IPv6", "2001:db8::5", in, "not an IPv4 address"},
		{"no blocks", "10.89.0.205", manifests(t, "worker2", "10.89.0.3", entry(t, "10.89.0.3", 20000, 20255)), "no blocks of node worker"},
	} {
		var got strings.Builder
		err := access(&got, strings.NewReader(c.in), "worker", c.kamailio)
		if err == nil || !strings.Contains(err.Error(), c.want) || got.Len() != 0 {
			t.Errorf("%s: got %q, %v; want no output and an error with %q", c.name, got.String(), err, c.want)
		}
	}
}

func TestAccessRemove(t *testing.T) {
	a := entry(t, "10.89.0.3", 20000, 20255)
	var got strings.Builder
	if err := remove(&got, strings.NewReader(manifests(t, "worker", "10.89.0.3", a)), "worker"); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`add chain inet dravoip input { type filter hook input priority filter; policy accept; }
add chain inet dravoip output { type filter hook output priority filter; policy accept; }
add counter inet dravoip backend-relay
add counter inet dravoip backend-syn
add counter inet dravoip backend-listener
add counter inet dravoip gate-%[1]s
flush chain inet dravoip input
delete chain inet dravoip input
flush chain inet dravoip output
delete chain inet dravoip output
delete counter inet dravoip backend-relay
delete counter inet dravoip backend-syn
delete counter inet dravoip backend-listener
delete counter inet dravoip gate-%[1]s
`, a.Name)
	if got.String() != want {
		t.Errorf("got\n%s\nwant\n%s", got.String(), want)
	}
}

// core matches a rule made only of expressions built into nf_tables.
var core = regexp.MustCompile(`^add rule inet dravoip \w+( (ip|ip6) (daddr|saddr)| (udp|tcp) (dport|sport)| (meta )?(skuid|iif)| !=| [0-9a-f.:/]+(-[0-9]+)?| \{ [0-9a-f.:/, ]+ \}| "[\w.-]+"| tcp flags & \(syn \| ack\) == syn| counter name "[\w.-]+"| accept| drop)+$`)

func TestRulesUseOnlyCoreExpressions(t *testing.T) {
	got, err := run(t, manifests(t, "worker", "10.89.0.3", entry(t, "10.89.0.3", 20000, 20255), entry(t, "192.0.2.7", 30000, 30003)))
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(got) {
		l = strings.TrimSuffix(l, "\n")
		if strings.HasPrefix(l, "add rule ") && !core.MatchString(l) {
			t.Errorf("rule uses more than the core expressions: %s", l)
		}
		if !strings.Contains(l, " inet dravoip") {
			t.Errorf("line outside table inet dravoip: %s", l)
		}
	}
	// The checker passes design 7.7's rules and fails the ones that need
	// a module.
	for _, c := range []struct {
		rule string
		ok   bool
	}{
		{`add rule inet dravoip input ip daddr 10.89.0.3 udp dport 25001 ip saddr 10.89.0.205 accept`, true},
		{`add rule inet dravoip output ip daddr 127.0.0.1 tcp dport { 26001, 26002 } meta skuid 10001 accept`, true},
		{`add rule inet dravoip output tcp sport { 26001 } meta skuid != 10001 drop`, true},
		{`add rule inet dravoip input iif != "lo" ip daddr 127.0.0.0/8 drop`, true},
		{`add rule inet dravoip output ip6 daddr ::1 tcp dport { 26001 } tcp flags & (syn | ack) == syn counter name "backend-syn" drop`, true},
		{`add rule inet dravoip output tcp flags & (syn | ack) == syn ct state new drop`, false},
		{`add rule inet dravoip input ct state established accept`, false},
		{`add rule inet dravoip input ip daddr 10.89.0.3 reject`, false},
		{`add rule inet dravoip input ip daddr 10.89.0.3 log drop`, false},
		{`add rule inet dravoip input meta ibrname "br0" drop`, false},
		{`add rule bridge dravoip input ip daddr 10.89.0.3 drop`, false},
	} {
		if core.MatchString(c.rule) != c.ok {
			t.Errorf("%s: core match %v, want %v", c.rule, !c.ok, c.ok)
		}
	}
}
