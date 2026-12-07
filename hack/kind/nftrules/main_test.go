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
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const name = "ep-0123456789abcdef01234567"

// manifests is an EndpointOwnership with blocks, after a Pod and an object
// of another kind with a block of the same shape.
func manifests(blocks ...string) string {
	return "---\napiVersion: v1\nkind: Pod\nmetadata:\n  name: relay-1\n" +
		"---\napiVersion: example.com/v1\nkind: Other\nmetadata:\n  name: other\n" +
		"spec:\n  localIP: 10.89.0.9\n  blocks:\n" + block("ep-eeeeeeeeeeeeeeeeeeeeeeee", "10.89.0.9", 1, 2) +
		"---\napiVersion: dra.voip/v1alpha1\nkind: EndpointOwnership\nmetadata:\n  name: demo.10.89.0.3\n" +
		"spec:\n  localIP: 10.89.0.3\n  blocks:\n" + strings.Join(blocks, "")
}

func block(name, adv string, first, last int) string {
	return fmt.Sprintf("  - name: %q\n    advertisedIP: %q\n    mediaFirst: %d\n    mediaLast: %d\n", name, adv, first, last)
}

func run(t *testing.T, in string) (string, error) {
	t.Helper()
	var b strings.Builder
	err := rules(&b, strings.NewReader(in))
	return b.String(), err
}

func TestRules(t *testing.T) {
	got, err := run(t, manifests(block(name, "10.89.0.3", 20000, 20255), block("ep-ffffffffffffffffffffffff", "192.0.2.7", 30000, 30001)))
	if err != nil {
		t.Fatal(err)
	}
	want := `add table inet dravoip
add chain inet dravoip input { type filter hook input priority 0; policy accept; }
add counter inet dravoip "media-ep-0123456789abcdef01234567"
add counter inet dravoip "media-ep-ffffffffffffffffffffffff"
flush chain inet dravoip input
add rule inet dravoip input ip daddr 10.89.0.3 udp dport 20000-20255 counter name "media-ep-0123456789abcdef01234567"
add rule inet dravoip input ip daddr { 10.89.0.3, 192.0.2.7 } udp dport 30000-30001 counter name "media-ep-ffffffffffffffffffffffff"
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestRulesRefuse(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"no blocks", manifests(), "no blocks"},
		{"name that is not a device name", manifests(block(`ep-x" ; flush ruleset ; "`, "10.89.0.3", 20000, 20255)), "not a device name"},
		{"advertisedIP not an address", manifests(block(name, "10.89.0.3 }", 20000, 20255)), "ParseAddr"},
		{"mixed families", manifests(block(name, "2001:db8::1", 20000, 20255)), "out of shape"},
		{"media range reversed", manifests(block(name, "10.89.0.3", 20255, 20000)), "out of shape"},
		{"media past 65535", manifests(block(name, "10.89.0.3", 65535, 65536)), "out of shape"},
	} {
		got, err := run(t, c.in)
		if err == nil || !strings.Contains(err.Error(), c.want) || got != "" {
			t.Errorf("%s: got %q, %v; want no output and an error with %q", c.name, got, err, c.want)
		}
	}
}

// core matches a rule that uses only expressions built into nf_tables:
// payload, meta skuid and iif, cmp, range and anonymous sets, named
// counters, accept and drop. None of them loads a module.
var core = regexp.MustCompile(`^add rule inet dravoip \w+( (ip|ip6) (daddr|saddr)| (udp|tcp) (dport|sport)| (meta )?(skuid|iif)| !=| [0-9a-f.:/]+(-[0-9]+)?| \{ [0-9a-f.:/, ]+ \}| "[\w.-]+"| counter name "[\w.-]+"| accept| drop)+$`)

func TestRulesUseOnlyCoreExpressions(t *testing.T) {
	got, err := run(t, manifests(block(name, "10.89.0.3", 20000, 20255), block("ep-ffffffffffffffffffffffff", "192.0.2.7", 30000, 30001)))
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
