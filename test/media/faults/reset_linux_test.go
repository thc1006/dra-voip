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

package faults

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/nftcount"
)

// TestProbeResetsInNetns runs the reset probe's nft steps and reads the
// named counter as dra-voip-node does around each reset: the reset that
// zeroes it keeps its handle and the table's, so only a lower count shows
// it. Each reset zeroes its own counter, and the last step deletes the
// table. The audit records are read in the lab: a user namespace gets none.
func TestProbeResetsInNetns(t *testing.T) {
	if !inNetns(t) {
		return
	}
	nft := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("nft", args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("nft %q: %v\n%s", args, err, out)
		}
		return string(out)
	}
	read := func() (nftcount.Counter, uint64) {
		t.Helper()
		c, err := nftcount.Read(t.Context(), probeTable, "media-a")
		if err != nil {
			t.Fatal(err)
		}
		h, err := nftcount.TableHandle(t.Context(), probeTable)
		if err != nil {
			t.Fatal(err)
		}
		return c, h
	}
	// The packets of the rule's counter and of the set element's.
	ruleRE := regexp.MustCompile(`(?m)^\s+counter packets (\d+) bytes`)
	elemRE := regexp.MustCompile(`10\.0\.0\.1 counter packets (\d+) bytes`)
	packets := func(re *regexp.Regexp, list string) uint64 {
		t.Helper()
		m := re.FindStringSubmatch(list)
		if m == nil {
			t.Fatalf("no %s in:\n%s", re, list)
		}
		n, err := strconv.ParseUint(m[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The probe runs on the lab's Debian 13 nodes. An older nft, as
	// Debian 12's 1.0.6, has no reset rules and fails it on its syntax.
	if out, err := exec.Command("nft", "reset", "rules", "table", "inet", probeTable).CombinedOutput(); err != nil && strings.Contains(string(out), "syntax error") {
		t.Skipf("this nft has no reset rules:\n%s", out)
	}
	steps := probeSteps()
	last := len(steps) - 1
	nft(probeScript, steps[0]...)
	before, table := read()
	if before.Packets != 5 {
		t.Fatalf("media-a before the resets: %+v", before)
	}
	// What each reset zeroes: "reset counters", "reset rules" or
	// "reset element".
	reset := map[string]bool{}
	for _, args := range steps[1:last] {
		nft("", args...)
		reset[args[1]] = true
		want := func(kind string, n uint64) uint64 {
			if reset[kind] {
				return 0
			}
			return n
		}
		c, h := read()
		if c.Packets != want("counters", 5) || c.Handle != before.Handle || h != table {
			t.Errorf("after %q: counter %+v in table %d; want %d packets, handle %d, table %d", args, c, h, want("counters", 5), before.Handle, table)
		}
		list := nft("", "list", "table", "inet", probeTable)
		if r, e := packets(ruleRE, list), packets(elemRE, list); r != want("rules", 7) || e != want("element", 3) {
			t.Errorf("after %q: the rule's counter %d packets and the element's %d; want %d and %d", args, r, e, want("rules", 7), want("element", 3))
		}
	}
	if !reset["counters"] || !reset["rules"] || !reset["element"] {
		t.Errorf("the probe's resets %q leave a kind of counter out", steps[1:last])
	}
	nft("", steps[last]...)
	if _, err := nftcount.TableHandle(t.Context(), probeTable); err == nil {
		t.Errorf("table %s is still there after the probe's steps", probeTable)
	}
}
