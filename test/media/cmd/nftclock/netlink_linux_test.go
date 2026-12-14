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
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
)

// fakeConn keeps the rules of labChains, with handles across the table.
// Its Flush takes 2 ms and fails with err, if set. A replace keeps the
// handle, as the kernel does.
type fakeConn struct {
	rules          []*nftables.Rule
	batch          []*nftables.Rule
	next           uint64
	added, flushed time.Time
	err            error
}

func (c *fakeConn) AddRule(r *nftables.Rule) *nftables.Rule {
	c.added = time.Now()
	c.batch = append(c.batch, r)
	return r
}

func (c *fakeConn) ReplaceRule(r *nftables.Rule) *nftables.Rule { return c.AddRule(r) }

func (c *fakeConn) Flush() error {
	time.Sleep(2 * time.Millisecond) //nolint:forbidigo // the fake's flush takes 2 ms
	defer func() { c.batch, c.flushed = nil, time.Now() }()
	if c.err != nil {
		return c.err
	}
	for _, r := range c.batch {
		n := &nftables.Rule{Chain: r.Chain, Handle: r.Handle, UserData: r.UserData, Exprs: r.Exprs}
		i := slices.IndexFunc(c.rules, func(old *nftables.Rule) bool { return old.Handle == r.Handle })
		if i >= 0 {
			c.rules[i] = n
			continue
		}
		c.next++
		n.Handle = c.next
		c.rules = append(c.rules, n)
	}
	return nil
}

func (c *fakeConn) GetRules(_ *nftables.Table, ch *nftables.Chain) ([]*nftables.Rule, error) {
	var rs []*nftables.Rule
	for _, r := range c.rules {
		if r.Chain.Name == ch.Name {
			rs = append(rs, r)
		}
	}
	return rs, nil
}

func loadAll(c *fakeConn, cmds ...string) []string {
	var out bytes.Buffer
	s := &session{out: &out}
	for _, cmd := range cmds {
		s.doNetlink(c, cmd)
	}
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
}

const hold = `add rule bridge dravoip_lab pre iifname "lm-ua-2" udp dport 30000-30099 counter drop comment "dravoip:unblock"`

func TestNetlinkInject(t *testing.T) {
	c := &fakeConn{}
	release := `replace rule bridge dravoip_lab pre handle 1 iifname "lm-ua-2" udp dport 30000-30099 counter comment "dravoip:unblock"`
	lines := loadAll(c, "prep "+hold, "inject unblock "+release)
	want := []string{"echo prep " + hold + " # handle 1", "ok", "echo unblock " + release + " # handle 1"}
	if len(lines) != 4 || strings.Join(lines[:3], "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s\nwant:\n%s\ninject unblock E_MIN E_MAX", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	f := strings.Fields(lines[3])
	if len(f) != 4 || f[0] != "inject" || f[1] != "unblock" {
		t.Fatalf("reply %q, want inject unblock E_MIN E_MAX", lines[3])
	}
	eMin, err1 := strconv.ParseInt(f[2], 10, 64)
	eMax, err2 := strconv.ParseInt(f[3], 10, 64)
	if err := errors.Join(err1, err2); err != nil {
		t.Fatalf("reply %q: %v", lines[3], err)
	}
	if eMin > c.added.UnixNano() || eMax < c.flushed.UnixNano() {
		t.Errorf("[%d, %d] does not hold the rule's add at %d and the flush's return at %d",
			eMin, eMax, c.added.UnixNano(), c.flushed.UnixNano())
	}
}

func TestNetlinkErrors(t *testing.T) {
	c := &fakeConn{}
	lines := loadAll(c, `inject block add rule bridge dravoip_lab pre iifname "lm-ua-2" counter log comment "dravoip:block"`,
		"flush ruleset", "prep add table bridge dravoip_lab")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "error block ") || lines[1] != "error flush unknown command" ||
		!strings.HasPrefix(lines[2], "error prep not add or replace rule") || len(c.rules) != 0 {
		t.Errorf("lines %q, %d rules; want three errors and no rule", lines, len(c.rules))
	}
	c.err = errors.New("no such table")
	if lines := loadAll(c, "inject block "+hold); len(lines) != 1 || lines[0] != "error block no such table" {
		t.Errorf("lines %q, want the flush's error", lines)
	}
}

func TestNetlinkMissingID(t *testing.T) {
	c := &fakeConn{}
	lines := loadAll(c, "inject", "inject block", "prep")
	want := []string{"error inject missing ID or nft command", "error inject missing ID or nft command", "error prep missing ID or nft command"}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines %q, want %q", lines, want)
	}
}

func TestNetlinkMarshalError(t *testing.T) {
	// v0.3.0's Conn would fail every later Flush with this error.
	c := &fakeConn{}
	r, err := parseRule(hold)
	if err != nil {
		t.Fatal(err)
	}
	r.Exprs = append(r.Exprs, &expr.Numgen{Register: 1, Modulus: 2, Type: 9})
	var out bytes.Buffer
	if (&session{out: &out}).load(c, "inject", "block", hold, r) || !strings.HasPrefix(out.String(), "error block ") || !c.added.IsZero() {
		t.Errorf("load went on, or replied %q, or added the rule (%v); want the session to end with an error first", out.String(), c.added)
	}
}

func TestNetlinkHandleNotFound(t *testing.T) {
	// Two rules with the comment: the load is timed, but no handle is
	// echoed.
	c := &fakeConn{rules: []*nftables.Rule{{Chain: labChains[0], Handle: 9, UserData: userdata.AppendString(nil, userdata.TypeComment, "dravoip:unblock")}}, next: 9}
	lines := loadAll(c, "inject unblock "+hold)
	if want := fmt.Sprintf("detail unblock 2 rules with comment %q, want 1", "dravoip:unblock"); len(lines) != 2 || lines[0] != want ||
		!strings.HasPrefix(lines[1], "inject unblock ") {
		t.Errorf("lines %q, want %q and the inject reply", lines, want)
	}
}

func TestNetlinkList(t *testing.T) {
	c := &fakeConn{rules: []*nftables.Rule{{Chain: labChains[0], Handle: 3, Exprs: []expr.Any{&expr.Counter{Packets: 603, Bytes: 120600}},
		UserData: userdata.AppendString(nil, userdata.TypeComment, "dravoip:block")}, {Chain: labChains[1], Handle: 4}}}
	lines := loadAll(c, "list list table bridge dravoip_lab", "list list ruleset")
	want := []string{`rule handle 3 counter packets 603 bytes 120600 comment "dravoip:block"`, "rule handle 4", "end",
		"error list only list table bridge dravoip_lab"}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestNetlinkCut(t *testing.T) {
	c := &fakeConn{}
	out := `add rule bridge dravoip_lab post oifname "lg-worker-a" counter drop comment "dravoip:cut-in"`
	lines := loadAll(c, "prep "+hold, "inject cut-in "+out, "list list table bridge dravoip_lab")
	if lines[2] != "echo cut-in "+out+" # handle 2" || !slices.Contains(lines, `rule handle 2 counter packets 0 bytes 0 comment "dravoip:cut-in"`) ||
		!slices.Contains(lines, `rule handle 1 counter packets 0 bytes 0 comment "dravoip:unblock"`) || c.rules[1].Chain.Name != "post" {
		t.Errorf("reply %q; rules %+v", lines, c.rules)
	}
}
