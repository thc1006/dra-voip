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
	cmds := bufio.NewScanner(stdin)
	for cmds.Scan() {
		if c := strings.TrimSpace(cmds.Text()); c != "" {
			s.doNetlink(conn, c)
		}
	}
	if err := conn.CloseLasting(); err != nil {
		_, _ = fmt.Fprintf(stderr, "nftclock: %v\n", err)
		return 1
	}
	return 0
}

// doNetlink runs command c through conn. For prep and inject, E_min is
// read just before the rule goes into conn's batch and E_max once Flush
// returns, after the kernel committed the batch. The handle is looked up
// after that, by the rule's comment.
func (s *session) doNetlink(conn ruleConn, c string) {
	verb, rest, _ := strings.Cut(c, " ")
	tag := verb
	if verb == "inject" {
		tag, rest, _ = strings.Cut(rest, " ")
	}
	if verb == "list" {
		s.list(conn, rest)
		return
	}
	if verb != "prep" && verb != "inject" {
		s.reply("error", verb, "unknown command")
		return
	}
	r, err := parseRule(rest)
	if err != nil {
		s.reply("error", tag, err.Error())
		return
	}
	eMin := time.Now()
	if r.Handle != 0 {
		conn.ReplaceRule(r)
	} else {
		conn.AddRule(r)
	}
	err = conn.Flush()
	eMax := time.Now()
	if err != nil {
		s.reply("error", tag, err.Error())
		return
	}
	if h, err := handle(conn, r); err != nil {
		s.reply("detail", tag, err.Error())
	} else {
		s.reply("echo", tag, fmt.Sprintf("%s # handle %d", rest, h))
	}
	if verb == "prep" {
		_, _ = fmt.Fprintln(s.out, "ok")
		return
	}
	s.reply("inject", tag, fmt.Sprintf("%d %d", eMin.UnixNano(), eMax.UnixNano()))
}

// handle returns the handle of the one rule in labChain with r's comment.
func handle(conn ruleConn, r *nftables.Rule) (uint64, error) {
	want, _ := userdata.GetString(r.UserData, userdata.TypeComment)
	rules, err := conn.GetRules(labChain.Table, labChain)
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
// labChain: its handle, its counter and its comment, if it has them.
func (s *session) list(conn ruleConn, cmd string) {
	if cmd != "list table bridge dravoip_lab" {
		s.reply("error", "list", "only list table bridge dravoip_lab")
		return
	}
	rules, err := conn.GetRules(labChain.Table, labChain)
	if err != nil {
		s.reply("error", "list", err.Error())
		return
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
