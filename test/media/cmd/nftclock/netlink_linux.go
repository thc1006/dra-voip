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
	"bufio"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
)

// ruleConn is what -netlink uses of *nftables.Conn.
type ruleConn interface {
	AddRule(*nftables.Rule) *nftables.Rule
	ReplaceRule(*nftables.Rule) *nftables.Rule
	Flush() error
	GetRules(*nftables.Table, *nftables.Chain) ([]*nftables.Rule, error)
}

// runNetlink answers the commands on stdin as run does, loading each rule
// through one lasting netlink connection in place of nft.
func runNetlink(stdin io.Reader, stdout, stderr io.Writer) int {
	// With more Ps, a load's reply could wait about 3 ms for another
	// thread on the lab host, a nested guest.
	runtime.GOMAXPROCS(1)
	conn, err := nftables.New(nftables.AsLasting())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "nftclock: %v\n", err)
		return 1
	}
	s := &session{out: stdout}
	rc := 0
	cmds := bufio.NewScanner(stdin)
	for rc == 0 && cmds.Scan() {
		if c := strings.TrimSpace(cmds.Text()); c != "" && !s.doNetlink(conn, c) {
			rc = 1
		}
	}
	if err := conn.CloseLasting(); err != nil {
		_, _ = fmt.Fprintf(stderr, "nftclock: %v\n", err)
		return 1
	}
	return rc
}

// doNetlink runs command c through conn. It returns false if the session
// must end.
func (s *session) doNetlink(conn ruleConn, c string) bool {
	verb, rest, _ := strings.Cut(c, " ")
	tag := verb
	if verb == "inject" {
		tag, rest, _ = strings.Cut(rest, " ")
	}
	switch {
	case verb == "list":
		s.list(conn, rest)
		return true
	case verb != "prep" && verb != "inject":
		s.reply("error", verb, "unknown command")
		return true
	case tag == "" || rest == "":
		s.reply("error", verb, "missing ID or nft command")
		return true
	}
	r, err := parseRule(rest)
	if err != nil {
		s.reply("error", tag, err.Error())
		return true
	}
	return s.load(conn, verb, tag, rest, r)
}

// load loads r, the rule of command cmd. E_min is read just before r goes
// into conn's batch and E_max once Flush returns, after the kernel
// committed the batch. The handle is looked up after that, by r's
// comment. It returns false if r does not marshal.
func (s *session) load(conn ruleConn, verb, tag, cmd string, r *nftables.Rule) bool {
	// v0.3.0 keeps a marshal error in the Conn and returns it from every
	// later Flush, so such a rule must not reach conn.
	for _, e := range r.Exprs {
		if _, err := expr.Marshal(byte(r.Table.Family), e); err != nil {
			s.reply("error", tag, err.Error())
			return false
		}
	}
	eMin := time.Now()
	if r.Handle != 0 {
		conn.ReplaceRule(r)
	} else {
		conn.AddRule(r)
	}
	err := conn.Flush()
	eMax := time.Now()
	if err != nil {
		s.reply("error", tag, err.Error())
		return true
	}
	if h, err := handle(conn, r); err != nil {
		s.reply("detail", tag, err.Error())
	} else {
		s.reply("echo", tag, fmt.Sprintf("%s # handle %d", cmd, h))
	}
	if verb == "prep" {
		_, _ = fmt.Fprintln(s.out, "ok")
		return true
	}
	s.reply("inject", tag, fmt.Sprintf("%d %d", eMin.UnixNano(), eMax.UnixNano()))
	return true
}

// handle returns the handle of the one rule in r's chain with r's
// comment.
func handle(conn ruleConn, r *nftables.Rule) (uint64, error) {
	want, _ := userdata.GetString(r.UserData, userdata.TypeComment)
	rules, err := conn.GetRules(r.Table, r.Chain)
	if err != nil {
		return 0, err
	}
	var found []uint64
	for _, got := range rules {
		if c, ok := userdata.GetString(got.UserData, userdata.TypeComment); ok && c == want {
			found = append(found, got.Handle)
		}
	}
	if len(found) != 1 {
		return 0, fmt.Errorf("%d rules with comment %q, want 1", len(found), want)
	}
	return found[0], nil
}

// list answers list table bridge dravoip_lab with a line for each rule of
// labChains: its handle, its counter and its comment, if it has them.
func (s *session) list(conn ruleConn, cmd string) {
	if cmd != "list table bridge dravoip_lab" {
		s.reply("error", "list", "only list table bridge dravoip_lab")
		return
	}
	var rules []*nftables.Rule
	for _, c := range labChains {
		rs, err := conn.GetRules(labTable, c)
		if err != nil {
			s.reply("error", "list", err.Error())
			return
		}
		rules = append(rules, rs...)
	}
	for _, r := range rules {
		line := fmt.Sprintf("rule handle %d", r.Handle)
		for _, e := range r.Exprs {
			if c, ok := e.(*expr.Counter); ok {
				line += fmt.Sprintf(" counter packets %d bytes %d", c.Packets, c.Bytes)
			}
		}
		if c, ok := userdata.GetString(r.UserData, userdata.TypeComment); ok {
			line += fmt.Sprintf(" comment %q", c)
		}
		_, _ = fmt.Fprintln(s.out, line)
	}
	_, _ = fmt.Fprintln(s.out, "end")
}
