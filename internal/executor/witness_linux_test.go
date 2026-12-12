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

package executor

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/thc1006/dra-voip/internal/binrpc"
)

// counters sets the end and begin counts of set s.
func counters(ctl *fakeCtl, s, end, begin int) {
	ctl.tables["adme"][strconv.Itoa(s)] = strconv.Itoa(end)
	ctl.tables["admb"][strconv.Itoa(s)] = strconv.Itoa(begin)
}

func TestClosedSets(t *testing.T) {
	e, ctl, _ := applier(t)
	// 7 is a candidate; 8 is not; 9 has no keys at all; 10 has a call in
	// flight; 11 left the list but not yet its key; 12 holds a string.
	ctl.tables["cand"] = map[string]string{"sets": "7", "7": "4:1:claim-1:" + epoch, "8": "4:0:claim-1:" + epoch,
		"10": "2:0::", "11": "3:1:claim-2:" + epoch, "12": "1:0::"}
	counters(ctl, 7, 3, 3)
	counters(ctl, 8, 5, 5)
	counters(ctl, 10, 2, 3)
	counters(ctl, 11, 1, 1)
	ctl.tables["admb"]["12"], ctl.tables["adme"]["12"] = "x", "x"
	closed, fault, err := e.closedSets(t.Context(), []int32{7, 8, 9, 10, 11, 12})
	if err != nil || fault || !slices.Equal(closed, []int32{8, 9}) {
		t.Errorf("closedSets: %v, %v, %v; want [8 9]", closed, fault, err)
	}
	want := []string{"htable.dump cand", "htable.dump adme", "htable.dump admb", "pv.shvGet admfault"}
	for range 3 {
		want = append(want, "htable.dump adme", "htable.dump admb")
	}
	if !slices.Equal(ctl.calls, want) {
		t.Errorf("calls %q, want %q", ctl.calls, want)
	}
}

// An item of htable.dump without its name or value fails the dump: a
// missing value would read as the int 0.
func TestDumpMalformed(t *testing.T) {
	for _, item := range []binrpc.Value{
		{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Str, Name: "name", Str: "8"}}},
		{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Int, Name: "value"}}},
	} {
		e, ctl, _ := applier(t)
		ctl.reply["htable.dump"] = []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{
			{Kind: binrpc.Struct, Name: "slot", Members: []binrpc.Value{item}}}}}
		if keys, err := e.dump(t.Context(), "admb"); err == nil {
			t.Errorf("dump of %+v: %v, want an error", item, keys)
		}
	}
}

// A call that begins on a closed set between the reads of its counts, and
// fails the candidate check, makes them differ for one read.
func TestClosedSetsAdmissionBetweenCounts(t *testing.T) {
	e, ctl, _ := applier(t)
	counters(ctl, 8, 5, 5)
	reads := 0
	onCall(ctl, "htable.dump adm", func() {
		reads++
		switch reads {
		case 2:
			counters(ctl, 8, 5, 6)
		case 3:
			counters(ctl, 8, 6, 6)
		}
	})
	closed, _, err := e.closedSets(t.Context(), []int32{8})
	if err != nil || !slices.Equal(closed, []int32{8}) || len(ctl.calls) != 6 {
		t.Errorf("closedSets: %v, %v after %q; want [8] after one more read", closed, err, ctl.calls)
	}
}

// Call 1 passed the candidate check of set 8 before 8 left the candidates
// and is still in flight. Call 2, from an older list, begins and fails the
// check between the reads of the counts. Had the begin count been read
// first, the counts would be equal, and call 1's dialog maybe not yet in
// the walk.
func TestClosedSetsBeginReadFirst(t *testing.T) {
	e, ctl, _ := applier(t)
	counters(ctl, 8, 0, 1)
	reads := 0
	onCall(ctl, "htable.dump adm", func() {
		if reads++; reads == 2 {
			counters(ctl, 8, 1, 2)
		}
	})
	closed, _, err := e.closedSets(t.Context(), []int32{8})
	if err != nil || len(closed) != 0 {
		t.Errorf("closedSets: %v, %v; want set 8 open", closed, err)
	}
}

func TestClosedSetsCounterFault(t *testing.T) {
	for name, fail := range map[string]func(*fakeCtl){
		"admfault 1":        func(c *fakeCtl) { c.shv["admfault"] = 1 },
		"admfault unread":   func(c *fakeCtl) { c.fail["pv.shvGet"] = errors.New("ctl: connection reset") },
		"admfault no reply": func(c *fakeCtl) { c.reply["pv.shvGet"] = nil },
	} {
		e, ctl, _ := applier(t)
		fail(ctl)
		if _, fault, err := e.closedSets(t.Context(), []int32{8}); err != nil || !fault {
			t.Errorf("%s: closedSets: fault %v, %v; want a fault", name, fault, err)
		}
	}
}
