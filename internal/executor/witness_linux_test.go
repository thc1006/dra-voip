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
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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

// Kamailio answers htable.dump with one struct for each slot.
func TestDumpEachSlot(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.tables["evo"] = map[string]string{"a": "1"}
	first, _ := ctl.Call(t.Context(), "htable.dump", "evo")
	ctl.tables["evo"] = map[string]string{"b": "2", "c": "3"}
	second, _ := ctl.Call(t.Context(), "htable.dump", "evo")
	ctl.reply["htable.dump"] = slices.Concat(first, second)
	keys, err := e.dump(t.Context(), "evo")
	if err != nil || len(keys) != 3 || keys["a"].Int != 1 || keys["b"].Int != 2 || keys["c"].Int != 3 {
		t.Errorf("dump: %+v, %v; want a, b and c of two slots", keys, err)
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

// dialog is a dialog of dlg.list in state with the variables vars, as
// name, value pairs.
func dialog(state int32, vars ...string) binrpc.Value {
	vs := binrpc.Value{Kind: binrpc.Struct, Name: "variables"}
	for i := 0; i < len(vars); i += 2 {
		vs.Members = append(vs.Members, binrpc.Value{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Str, Name: vars[i], Str: vars[i+1]}}})
	}
	return binrpc.Value{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Int, Name: "h_entry", Int: 1},
		{Kind: binrpc.Int, Name: "state", Int: state}, {Kind: binrpc.Struct, Name: "profiles"}, vs}}
}

// dra is the variable of a call on set 8 of claim-1 and epoch.
const dra = "8:claim-1:" + epoch + ":1765560000.123456:d41d8cd98f00b204e9800998ecf8427e-1-8-o"

func TestWalk(t *testing.T) {
	e, ctl, _ := applier(t)
	other := "9:claim-2:" + epoch + ":1765560000.2:r"
	ctl.reply["dlg.list"] = []binrpc.Value{dialog(1, "dra", dra), dialog(2, "dra", dra), dialog(3, "x", "1", "dra", dra),
		dialog(4, "dra", dra), dialog(4, "dra", other), dialog(5, "dra", dra), dialog(5),
		// Live dialogs without their tuple.
		dialog(1), dialog(2, "x", dra), dialog(4, "dra", "8:claim-1:"+epoch), dialog(4, "dra", "0:claim-1:"+epoch+":1:r"),
		dialog(4, "dra", "8::"+epoch+":1:r"), dialog(4, "dra", "8:claim-1:"+strings.ToUpper(epoch)+":1:r")}
	counts, bad, err := e.walk(t.Context())
	want := map[tuple]v1alpha1.WitnessCount{
		{8, "claim-1", epoch}: {SetID: 8, ClaimUID: "claim-1", Epoch: epoch, Dialogs: 4, Accepted: 1, Establishing: 2, Established: 1},
		{9, "claim-2", epoch}: {SetID: 9, ClaimUID: "claim-2", Epoch: epoch, Dialogs: 1, Established: 1},
	}
	got := map[tuple]v1alpha1.WitnessCount{}
	for k, c := range counts {
		got[k] = *c
	}
	if err != nil || bad != 6 || !maps.Equal(got, want) {
		t.Errorf("walk: %+v, %d without a tuple, %v; want %+v, 6", got, bad, err, want)
	}
	for _, d := range []binrpc.Value{dialog(0, "dra", dra), dialog(6, "dra", dra), {Kind: binrpc.Struct}} {
		ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", dra), d}
		if _, _, err := e.walk(t.Context()); err == nil {
			t.Errorf("walk of %+v: no error", d)
		}
	}
}

func TestRead(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", dra)}
	start := time.Now()
	var walked time.Time
	onCall(ctl, "dlg.list", func() { walked = time.Now() })
	r, err := e.read(t.Context(), []int32{8})
	want := []string{"htable.get tok token", "htable.dump cand", "htable.dump adme", "htable.dump admb", "pv.shvGet admfault",
		"dlg.list", "htable.dump evo", "htable.dump evt", "pv.shvGet admfault", "htable.get tok token"}
	// The read time is taken at the first token.
	if err != nil || r.token != "tok-1" || r.time.Before(start) || r.time.After(walked) || !slices.Equal(r.closed, []int32{8}) ||
		r.fault || len(r.counts) != 1 || r.unattributed != 0 || !slices.Equal(ctl.calls, want) {
		t.Errorf("read: %+v, %v after %q; want tok-1, set 8 closed, one tuple after %q", r, err, ctl.calls, want)
	}
}

// A call that picked set 8 before it left the candidates begins on it
// only after the counts are read. It fails the check of 8's key, so it
// gets no dialog on 8, and 8 is closed with what the walk counts.
func TestReadSetLeftBeforeBegin(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.tables["cand"] = map[string]string{"sets": "7", "7": "4:1:claim-1:" + epoch, "8": "5:0:claim-1:" + epoch}
	onCall(ctl, "dlg.list", func() { counters(ctl, 8, 1, 1) })
	r, err := e.read(t.Context(), []int32{8})
	if err != nil || !slices.Equal(r.closed, []int32{8}) || len(r.counts) != 0 {
		t.Errorf("read: %+v, %v; want set 8 closed without dialogs", r, err)
	}
}

// Admissions to a candidate set during the walk change no closed set and
// do not make the read start again.
func TestReadAdmissionDuringWalk(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.tables["cand"] = map[string]string{"sets": "7", "7": "4:1:claim-1:" + epoch}
	onCall(ctl, "dlg.list", func() {
		counters(ctl, 7, 1, 2)
		ctl.reply["dlg.list"] = []binrpc.Value{dialog(1, "dra", "7:claim-1:"+epoch+":1:r")}
	})
	r, err := e.read(t.Context(), []int32{7, 8})
	if err != nil || !slices.Equal(r.closed, []int32{8}) || len(r.counts) != 1 || len(ctl.calls) != 10 {
		t.Errorf("read: %+v, %v after %d calls; want set 8 closed, set 7 counted, in one read", r, err, len(ctl.calls))
	}
}

// Without the token or one of the tables of Kamailio there is no reading.
func TestReadUnanswered(t *testing.T) {
	errRead := errors.New("ctl: i/o timeout")
	for _, call := range []string{"htable.get tok token", "htable.dump cand", "htable.dump adme", "htable.dump admb",
		"dlg.list", "htable.dump evo", "htable.dump evt"} {
		e, ctl, _ := applier(t)
		failOn(ctl, call, errRead)
		if r, err := e.read(t.Context(), []int32{8}); !errors.Is(err, errRead) || r.token != "" {
			t.Errorf("%s: read %+v, %v; want none and %v", call, r, err, errRead)
		}
	}
}

func TestReadTokenChanged(t *testing.T) {
	e, ctl, _ := applier(t)
	onCall(ctl, "dlg.list", func() {
		if ctl.tables["tok"]["token"] == "tok-1" {
			ctl.tables["tok"]["token"] = "tok-2"
		}
	})
	if r, err := e.read(t.Context(), []int32{8}); err != nil || r.token != "tok-2" {
		t.Errorf("read: %+v, %v; want one read under tok-2", r, err)
	}

	// A token that changes each time, or goes, gives no reading.
	n := 0
	onCall(ctl, "dlg.list", func() {
		n++
		ctl.tables["tok"]["token"] = "tok-" + strconv.Itoa(n+2)
	})
	if _, err := e.read(t.Context(), []int32{8}); err == nil || n != 6 {
		t.Errorf("read: %v after %d walks; want an error after 6", err, n)
	}
	onCall(ctl, "dlg.list", func() { delete(ctl.tables["tok"], "token") })
	if _, err := e.read(t.Context(), []int32{8}); err == nil {
		t.Error("read: no error when the token went")
	}
	ctl.calls = nil
	if _, err := e.read(t.Context(), []int32{8}); err == nil || len(ctl.calls) != 1 {
		t.Errorf("read without a token: %v after %q; want an error after the token", err, ctl.calls)
	}
}

// A counter fault seen only after the walk closes no set either.
func TestReadCounterFaultAfterWalk(t *testing.T) {
	e, ctl, _ := applier(t)
	onCall(ctl, "dlg.list", func() { ctl.shv["admfault"] = 1 })
	if r, err := e.read(t.Context(), []int32{8}); err != nil || !r.fault || len(r.closed) != 0 {
		t.Errorf("read: %+v, %v; want a fault and no set closed", r, err)
	}
}

func TestReadOutstanding(t *testing.T) {
	e, ctl, _ := applier(t)
	// One call of set 8 is live, one has ended and owes evidence; all of
	// set 9's have ended, one owes it; those of set 10 owe none.
	ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", dra), dialog(5)}
	evidence(ctl, "8:claim-1:"+epoch, 2)
	evidence(ctl, "9:claim-2:"+epoch, 1)
	evidence(ctl, "10:claim-3:"+epoch, 0)
	ctl.tables["evt"]["now"] = "1765560000123:1765560000"
	r, err := e.read(t.Context(), nil)
	got := map[tuple]v1alpha1.WitnessCount{}
	for k, c := range r.counts {
		got[k] = *c
	}
	want := map[tuple]v1alpha1.WitnessCount{
		{8, "claim-1", epoch}: {SetID: 8, ClaimUID: "claim-1", Epoch: epoch, Dialogs: 1, Established: 1, TerminalOutstanding: 2},
		{9, "claim-2", epoch}: {SetID: 9, ClaimUID: "claim-2", Epoch: epoch, TerminalOutstanding: 1},
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("read: %+v, %v; want %+v", got, err, want)
	}
}

// A malformed evo, or a tuple without its times in evt, gives no reading.
func TestReadOutstandingMalformed(t *testing.T) {
	k := "8:claim-1:" + epoch
	for name, bad := range map[string]func(*fakeCtl){
		"two fields":  func(c *fakeCtl) { evidence(c, "8:"+epoch, 1) },
		"set 0":       func(c *fakeCtl) { evidence(c, "0:claim-1:"+epoch, 1) },
		"short epoch": func(c *fakeCtl) { evidence(c, "8:claim-1:0123", 1) },
		"negative":    func(c *fakeCtl) { evidence(c, k, -1) },
		"a string":    func(c *fakeCtl) { evidence(c, k, 1); c.tables["evo"][k] = "x" },
		"no b":        func(c *fakeCtl) { evidence(c, k, 0); delete(c.tables["evt"], k+":b") },
		"no r":        func(c *fakeCtl) { evidence(c, k, 0); delete(c.tables["evt"], k+":r") },
	} {
		e, ctl, api := applier(t)
		bad(ctl)
		if r, err := e.read(t.Context(), nil); reason(err) != "EvidenceCounters" || len(api.warnings) != 0 {
			t.Errorf("%s: read %+v, %v, warnings %q; want an EvidenceCounters refusal and no Event", name, r, err, api.warnings)
		}
	}
}

const nonce = "00112233445566778899aabbccddeeff"

// record is an EndpointOwnership with a block on each of sets, and the
// witness request of nonce for them.
func record(name string, sets ...int32) v1alpha1.EndpointOwnership {
	eo := v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: name}}
	for i, s := range sets {
		eo.Spec.Blocks = append(eo.Spec.Blocks, v1alpha1.BlockEntry{Name: "b" + strconv.Itoa(i), KamailioSetID: s})
	}
	eo.Status.WitnessRequest = v1alpha1.WitnessRequest{Nonce: nonce, SetIDs: sets}
	return eo
}

// call is the dra of a call on set s.
func call(s int) string { return strconv.Itoa(s) + ":claim-1:" + epoch + ":1:r" }

func TestWitness(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8, 9), record("eo-b", 10)}
	api.eos[0].Spec.Blocks[1].Retired = true
	// A block added after the request.
	api.eos[0].Spec.Blocks = append(api.eos[0].Spec.Blocks, v1alpha1.BlockEntry{Name: "b2", KamailioSetID: 13})
	ctl.tables["cand"] = map[string]string{"sets": "8", "8": "4:1:claim-1:" + epoch}
	// Set 10 is eo-b's; sets 11 and 12 are no record's.
	ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", call(8)), dialog(1, "dra", call(10)), dialog(2, "dra", call(11)),
		dialog(4, "dra", call(11)), dialog(1), dialog(3, "dra", call(13))}
	evidence(ctl, "8:claim-1:"+epoch, 1)
	evidence(ctl, "9:claim-1:"+epoch, 1)
	evidence(ctl, "11:claim-1:"+epoch, 1)
	evidence(ctl, "12:claim-1:"+epoch, 3)
	ctl.tables["evt"]["now"] = "1765560010000000000:1765560010"
	if err := e.Witness(t.Context(), "eo-a"); err != nil {
		t.Fatal(err)
	}
	w := api.eos[0].Status.Witness
	read, err := time.Parse(time.RFC3339Nano, w.ReadTime)
	want := []v1alpha1.WitnessCount{{SetID: 8, ClaimUID: "claim-1", Epoch: epoch, Dialogs: 1, Established: 1, TerminalOutstanding: 1},
		{SetID: 9, ClaimUID: "claim-1", Epoch: epoch, TerminalOutstanding: 1},
		{SetID: 13, ClaimUID: "claim-1", Epoch: epoch, Dialogs: 1, Establishing: 1}}
	if w.Nonce != nonce || w.Source != "kamailio" || w.KamailioToken != "tok-1" || err != nil || time.Since(read) > time.Minute ||
		!slices.Equal(w.ClosedSetIDs, []int32{9}) || w.CounterFault || !slices.Equal(w.Counts, want) || w.Unattributed != 6 {
		t.Errorf("witness %+v, read time %v; want set 9 closed, %+v, 6 unattributed", w, err, want)
	}
	if api.eos[1].Status.Witness.Nonce != "" {
		t.Errorf("eo-b got witness %+v", api.eos[1].Status.Witness)
	}
	// rtpengine.show all comes before the read's first token.
	if i, j := slices.Index(ctl.calls, "rtpengine.show all"), slices.Index(ctl.calls, "htable.dump cand"); i < 0 || i >= j-1 {
		t.Errorf("calls %q, want rtpengine.show all before the token the read begins with", ctl.calls)
	}

	// An answered request is not read again.
	ctl.calls = nil
	if err := e.Witness(t.Context(), "eo-a"); err != nil || slices.Contains(ctl.calls, "dlg.list") {
		t.Errorf("Witness of an answered request: %v after %q", err, ctl.calls)
	}
}

// A set is not closed while a UA of its last calls may still send media,
// which takes 5 s from a reply that ended a call and 41 s from a BYE.
func TestWitnessWaitsForMedia(t *testing.T) {
	for _, c := range []struct {
		name string
		b, r int // seconds before evt's now
		want []int32
	}{
		{"answered 1 s ago", 100, 1, []int32{9}},
		{"answered 6 s ago", 100, 6, []int32{8, 9}},
		{"BYE 40 s ago", 40, 100, []int32{9}},
		{"BYE 42 s ago", 42, 100, []int32{8, 9}},
	} {
		e, ctl, api := applier(t)
		api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8, 9)}
		k := "8:claim-1:" + epoch
		evidence(ctl, k, 0)
		evt := ctl.tables["evt"]
		evt["now"], evt[k+":b"], evt[k+":r"] = "1000000000000:1765560000", strconv.Itoa(1000-c.b), strconv.Itoa(1000-c.r)
		if err := e.Witness(t.Context(), "eo-a"); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if w := api.eos[0].Status.Witness; w.Nonce != nonce || !slices.Equal(w.ClosedSetIDs, c.want) {
			t.Errorf("%s: witness %+v, want sets %v closed", c.name, w, c.want)
		}
	}
}

// Without evt's now there is no witness of a closed set that had calls.
func TestWitnessWithoutNow(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8)}
	evidence(ctl, "8:claim-1:"+epoch, 0)
	if err := e.Witness(t.Context(), "eo-a"); err == nil || api.eos[0].Status.Witness.Nonce != "" {
		t.Errorf("Witness: %v, wrote %+v; want an error and none", err, api.eos[0].Status.Witness)
	}
}

// A set of no record counts in the witness of the record on its member's
// IP, nowhere on another IP while the executor's record has its relay, and as
// unattributed when rtpengine.show all lists no member of it with an address.
// A set of another record counts there, even with its member on this
// record's IP.
func TestWitnessShowAll(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8), record("eo-b", 23)}
	api.eos[0].Spec.LocalIP = "10.0.0.1"
	relay := Applied{Content: `{"claimUID":"claim-1","epoch":"` + epoch + `"}`}
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{20: relay, 21: relay, 22: relay}})
	// Set 7 is on 10.0.0.1 already, set 24 too, by an IPv4-mapped address;
	// set 22 is listed nowhere.
	ctl.nodes = append(ctl.nodes, Row{SetID: 20, URL: "udp:10.0.0.9:2223"}, Row{SetID: 21, URL: "udp:relay-21:2223"},
		Row{SetID: 23, URL: "udp:10.0.0.1:2224"}, Row{SetID: 24, URL: "udp6:[::ffff:10.0.0.1]:2225"})
	ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", call(7)), dialog(4, "dra", call(20)), dialog(4, "dra", call(21)),
		dialog(1, "dra", call(22)), dialog(2, "dra", call(22)), dialog(4, "dra", call(23)), dialog(4, "dra", call(24))}
	if err := e.Witness(t.Context(), "eo-a"); err != nil {
		t.Fatal(err)
	}
	w := api.eos[0].Status.Witness
	want := []v1alpha1.WitnessCount{{SetID: 7, ClaimUID: "claim-1", Epoch: epoch, Dialogs: 1, Established: 1},
		{SetID: 24, ClaimUID: "claim-1", Epoch: epoch, Dialogs: 1, Established: 1}}
	if !slices.Equal(w.Counts, want) || w.Unattributed != 3 {
		t.Errorf("witness %+v; want %+v and 3 unattributed", w, want)
	}
}

// The calls of an unowned set are its member's only as far as the record
// has their relay as the set's. Others may be on the address of a member
// that the set had before, so they count as unattributed.
func TestWitnessOldMember(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", call(7))}
	eo := &api.eos[0]
	eo.Spec.LocalIP, eo.Spec.Blocks = "10.0.0.1", nil
	check := func(name string, count bool, unattributed int64) {
		t.Helper()
		eo.Status.Witness, eo.Status.WitnessRequest = v1alpha1.Witness{}, v1alpha1.WitnessRequest{Nonce: nonce}
		if err := e.Witness(t.Context(), "eo-1"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if w := eo.Status.Witness; (len(w.Counts) == 1) != count || w.Unattributed != unattributed {
			t.Errorf("%s: witness %+v; want its call counted: %t, %d unattributed", name, w, count, unattributed)
		}
	}
	check("the member's record", true, 0)
	eo.Spec.LocalIP = "10.0.0.2"
	check("another record", false, 0)

	// The set's next SetAuthority has another member.
	eo.Spec.LocalIP = "10.0.0.1"
	next := &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7", UID: "uid-2"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:10.0.0.9:2223", Revision: 1}}
	api.sets["set-7"] = next
	for range 4 {
		_ = e.reconcile(t.Context())
	}
	if len(ctl.nodes) != 1 || ctl.nodes[0].URL != next.Spec.Member {
		t.Fatalf("Kamailio lists %+v, want the next member alone", ctl.nodes)
	}
	check("the last member's record", false, 1)
	next.Spec = v1alpha1.SetAuthoritySpec{SetID: 7, Member: next.Spec.Member, Revision: 2, Term: 3, ClaimUID: "claim-1", Epoch: "f" + epoch[1:], Available: true}
	_ = e.reconcile(t.Context())
	check("the last member's record, once the set has a relay", false, 1)
}

func TestWitnessCounterFault(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8)}
	ctl.shv["admfault"] = 1
	if err := e.Witness(t.Context(), "eo-a"); err != nil {
		t.Fatal(err)
	}
	if w := api.eos[0].Status.Witness; w.Nonce != nonce || !w.CounterFault || len(w.ClosedSetIDs) != 0 {
		t.Errorf("witness %+v, want a counter fault and no set closed", w)
	}
}

// The witness reports Kamailio's own state, so a ControlTerm's term below
// the committed one, which keeps Kamailio closed, does not stop it.
func TestWitnessTermBehind(t *testing.T) {
	e, _, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8)}
	api.term.Spec.Term = 2
	store(t, e, Record{Term: 3, Incarnation: "tok-1", TermBehind: true, BehindTerm: 2})
	if err := e.Witness(t.Context(), "eo-a"); err != nil || api.eos[0].Status.Witness.Nonce != nonce {
		t.Errorf("Witness: %v, witness %+v; want one written", err, api.eos[0].Status.Witness)
	}
}

// A set with two members lasts until an administrator removes a row, so
// the Warning says how.
func TestWitnessSetMembersRemedy(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8)}
	ctl.nodes = append(ctl.nodes, Row{SetID: 7, URL: "udp:10.0.0.2:2223"})
	err := e.Witness(t.Context(), "eo-a")
	want := "no witness is written: kamailio lists members udp:10.0.0.1:2223, udp:10.0.0.2:2223 of set 7; " +
		"the executor removes those that its SetAuthority does not name"
	if reason(err) != "SetMembers" || !slices.Equal(api.messages, []string{want}) {
		t.Errorf("Witness: %v, Warning messages %q; want a SetMembers refusal and %q", err, api.messages, want)
	}
}

// reason returns the reason of err's refusal, or "".
func reason(err error) string {
	if r, ok := errors.AsType[*refusal](err); ok {
		return r.reason
	}
	return ""
}

// A refusal that lasts records one Warning for each record, however
// often the record comes, and one again once a witness was written
// between.
func TestWitnessWarnsOnce(t *testing.T) {
	e, _, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8, 8), record("eo-b", 9)}
	for _, name := range []string{"eo-a", "eo-a", "eo-b", "eo-a"} {
		if err := e.Witness(t.Context(), name); reason(err) != "SetShared" {
			t.Fatalf("Witness of %s: %v; want a SetShared refusal", name, err)
		}
	}
	api.eos[0].Spec.Blocks = api.eos[0].Spec.Blocks[:1]
	if err := e.Witness(t.Context(), "eo-a"); err != nil {
		t.Fatal(err)
	}
	api.eos[0].Spec.Blocks = append(api.eos[0].Spec.Blocks, v1alpha1.BlockEntry{Name: "b1", KamailioSetID: 8})
	api.eos[0].Status.WitnessRequest.Nonce = "ffeeddccbbaa99887766554433221100"
	if err := e.Witness(t.Context(), "eo-a"); reason(err) != "SetShared" {
		t.Fatalf("Witness of eo-a again: %v; want a SetShared refusal", err)
	}
	if want := []string{"SetShared", "SetShared", "SetShared"}; !slices.Equal(api.warnings, want) {
		t.Errorf("warnings %q; want %q: eo-a's, eo-b's and eo-a's after its witness", api.warnings, want)
	}
}

// Each closed set waits for the media of its own calls.
func TestWitnessWaitsForEachSet(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8, 9, 10, 11)}
	evt := ctl.tables["evt"]
	evt["now"] = "1000000000000:1765560000"
	// Set 12 is not asked for.
	for s, ago := range map[int]int{8: 1, 9: 1, 10: 100, 11: 1, 12: 1} {
		k := strconv.Itoa(s) + ":claim-1:" + epoch
		evidence(ctl, k, 0)
		evt[k+":b"], evt[k+":r"] = strconv.Itoa(1000-100), strconv.Itoa(1000-ago)
	}
	if err := e.Witness(t.Context(), "eo-a"); err != nil {
		t.Fatal(err)
	}
	if w := api.eos[0].Status.Witness; w.Nonce != nonce || !slices.Equal(w.ClosedSetIDs, []int32{10}) {
		t.Errorf("witness %+v, want set 10 alone closed", w)
	}
}

func TestWitnessNotWritten(t *testing.T) {
	for name, c := range map[string]struct {
		eos           []v1alpha1.EndpointOwnership
		lost, noToken bool
		node          Row
		showFails     bool
		warning       string
	}{
		"set in two records":    {eos: []v1alpha1.EndpointOwnership{record("eo-a", 8), record("eo-b", 9, 8)}, warning: "SetShared"},
		"a later set in two":    {eos: []v1alpha1.EndpointOwnership{record("eo-a", 7, 8), record("eo-b", 9, 8)}, warning: "SetShared"},
		"set on two blocks":     {eos: []v1alpha1.EndpointOwnership{record("eo-a", 8, 8)}, warning: "SetShared"},
		"set with two members":  {eos: []v1alpha1.EndpointOwnership{record("eo-a", 8)}, node: Row{SetID: 7, URL: "udp:10.0.0.2:2223"}, warning: "SetMembers"},
		"show all fails":        {eos: []v1alpha1.EndpointOwnership{record("eo-a", 8)}, showFails: true},
		"record lost":           {eos: []v1alpha1.EndpointOwnership{record("eo-a", 8)}, lost: true, warning: "RecordLost"},
		"no EndpointOwnership":  {eos: []v1alpha1.EndpointOwnership{record("eo-b", 8)}},
		"Kamailio not open yet": {eos: []v1alpha1.EndpointOwnership{record("eo-a", 8)}, noToken: true},
	} {
		e, ctl, api := applier(t)
		api.eos = c.eos
		if c.lost {
			lose(t, e)
		}
		if c.noToken {
			delete(ctl.tables["tok"], "token")
		}
		if c.node.SetID != 0 {
			ctl.nodes = append(ctl.nodes, c.node)
		}
		if c.showFails {
			ctl.fail["rtpengine.show"] = errors.New("ctl: connection reset")
		}
		err := e.Witness(t.Context(), "eo-a")
		if err == nil || api.eos[0].Status.Witness.Nonce != "" || slices.Contains(ctl.calls, "htable.dump cand") ||
			c.warning != "" && !slices.Equal(api.warnings, []string{c.warning}) {
			t.Errorf("%s: Witness: %v, witness %+v, warnings %q after %q; want an error, no witness, warning %q",
				name, err, api.eos[0].Status.Witness, api.warnings, ctl.calls, c.warning)
		}
	}
}

// Bounds of evo that should hold get Warning Events, and the reading.
func TestReadOutstandingBound(t *testing.T) {
	e, ctl, api := applier(t)
	for i, n := range []int{0, 1, 0} {
		evidence(ctl, fmt.Sprintf("8:claim-%d:%s", i, epoch), n)
	}
	evidence(ctl, "9:claim-1:"+epoch, 11999)
	evidence(ctl, "9:claim-2:"+epoch, 12000)
	if _, err := e.read(t.Context(), nil); err != nil || len(api.warnings) != 1 || !strings.Contains(api.messages[0], "3 tuples of set 8") {
		t.Errorf("read: %v, warnings %q; want one of 3 tuples of set 8", err, api.messages)
	}
	// An alert that is not recorded holds back no reading.
	api.warnings, api.messages, api.warnErr = nil, nil, errors.New("events are forbidden")
	evidence(ctl, "10:claim-1:"+epoch, 1)
	if _, err := e.read(t.Context(), nil); err != nil || len(api.warnings) != 2 || !strings.Contains(api.messages[1], "24001 calls") {
		t.Errorf("read: %v, warnings %q; want a second one of 24001 calls", err, api.messages)
	}
}

// A dlg.list of more dialogs than a Kamailio supports gives no reading.
func TestWalkTooManyDialogs(t *testing.T) {
	e, ctl, api := applier(t)
	ctl.reply["dlg.list"] = slices.Repeat([]binrpc.Value{dialog(4, "dra", dra)}, maxDialogs)
	if counts, _, err := e.walk(t.Context()); err != nil || len(api.warnings) != 0 || counts[tuple{8, "claim-1", epoch}].Established != maxDialogs {
		t.Errorf("walk of %d dialogs: %v, warnings %q; want them counted", maxDialogs, err, api.warnings)
	}
	ctl.reply["dlg.list"] = append(ctl.reply["dlg.list"], dialog(1))
	if _, _, err := e.walk(t.Context()); reason(err) != "TooManyDialogs" {
		t.Errorf("walk of %d dialogs: %v; want a TooManyDialogs refusal", maxDialogs+1, err)
	}

	// So do a reply too large for the client and a fault of Kamailio's.
	for _, err := range []error{fmt.Errorf("binrpc: dlg.list: %w: 67108900 bytes, more than 67108864", binrpc.ErrReplyTooLarge),
		&binrpc.Fault{Code: 500, Message: "Internal server error processing '{': buffer too small (overflow) (-2)"}} {
		ctl.fail["dlg.list"] = err
		if _, _, werr := e.walk(t.Context()); reason(werr) != "TooManyDialogs" {
			t.Errorf("walk failing with %v: %v; want a TooManyDialogs refusal", err, werr)
		}
	}
	// Other failures are no refusal.
	ctl.fail["dlg.list"] = &binrpc.Fault{Code: 500, Message: "command dlg.list not found"}
	if _, _, err := e.walk(t.Context()); err == nil || reason(err) != "" || len(api.warnings) != 0 {
		t.Errorf("walk without the dialog module: %v, warnings %q; want an error alone", err, api.warnings)
	}
}
