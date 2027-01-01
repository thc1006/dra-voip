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

package reconcile

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	clocktesting "k8s.io/utils/clock/testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// date is the Date of the API server's responses.
var date = time.Date(2026, 12, 8, 1, 2, 3, 0, time.UTC)

// withAPI is a node at generation 5 whose record is as written last.
func withAPI() (*Reconciler, *fakeLedger, *fakeAPI) {
	l := &fakeLedger{rec: fakeRecord{local: 5, acked: 5, writeIDs: []ids.WriteID{lastWrite}}}
	a := newFakeAPI(base())
	a.date, a.readTime = date, date
	r := New(Config{Name: recordName, MachineUUID: thisMachine, Incarnation: 2, BootNonce: thisBoot,
		WitnessSource: v1alpha1.WitnessSourceNone, External: a, Ledger: l, Clock: clocktesting.NewFakeClock(time.Now())})
	return r, l, a
}

func TestWitnessRequestRewrittenOnce(t *testing.T) {
	for replaced, ok := range []bool{true, true, false} {
		r, _, a := withAPI()
		a.replace = replaced
		_, err := r.witness(t.Context(), Grant, "", ids.Nonce{5})
		if (err == nil) != ok || a.requests != min(replaced+1, 2) {
			t.Errorf("replaced %d times: %d requests, %v", replaced, a.requests, err)
		}
	}
	r, _, a := withAPI()
	if _, err := r.witness(t.Context(), Grant, "", ids.Nonce{5}); err != nil {
		t.Fatal(err)
	}
	if req := a.history[1].Status.WitnessRequest; req.Nonce != (ids.Nonce{5}).String() || len(req.SetIDs) != 2 || req.SetIDs[0] != 1 || req.SetIDs[1] != 3 {
		t.Errorf("request %+v, want nonce 05... and sets 1, 3", req)
	}
}

func TestWitnessNoneMode(t *testing.T) {
	for _, c := range []struct {
		node, controller string
		ok               bool
	}{
		{v1alpha1.WitnessSourceNone, v1alpha1.WitnessSourceNone, true},
		{v1alpha1.WitnessSourceNone, v1alpha1.WitnessSourceKamailio, false},
		{v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceNone, false},
		{v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceKamailio, true},
	} {
		r, _, a := withAPI()
		r.WitnessSource, a.controller = c.node, c.controller
		// A Kamailio witness needs one block per set; base() has set 3 twice.
		if c.node == v1alpha1.WitnessSourceKamailio {
			a.history[0].Spec.Blocks = a.history[0].Spec.Blocks[:2]
		}
		// An ignored answer is followed by a replaced request, which
		// ends the wait after one rewrite.
		a.replaceAnswered = !c.ok
		_, err := r.witness(t.Context(), AddBlock, "", ids.Nonce{5})
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrRetry) {
			t.Errorf("node %s, controller %s: %v", c.node, c.controller, err)
		}
	}
}

// A kamailio witness without a token cannot show that its read stayed in
// one Kamailio lifetime, so it is not used (design L634).
func TestWitnessWithoutToken(t *testing.T) {
	r, _, a := withAPI()
	r.WitnessSource, a.controller, a.noToken = v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceKamailio, true
	if _, err := r.witness(t.Context(), Grant, "", ids.Nonce{5}); !errors.Is(err, ErrRetry) || !strings.Contains(err.Error(), "no Kamailio token") {
		t.Errorf("%v, want ErrRetry for the token", err)
	}
}

// witnessBlocks returns a record's blocks and those of state.db: a is the
// target, b and e are held, c is Cooling, d has no local record, e and f
// share set 5, g is Quarantined and h Retired.
func witnessBlocks() ([]v1alpha1.BlockEntry, map[string]Holding) {
	var blocks []v1alpha1.BlockEntry
	for name, set := range map[string]int32{"a": 1, "b": 2, "c": 3, "d": 4, "e": 5, "f": 5, "g": 7, "h": 8} {
		blocks = append(blocks, v1alpha1.BlockEntry{Name: name, KamailioSetID: set})
	}
	held := map[string]Holding{"a": {State: "Available"}, "b": {State: "Serving", Epoch: ids.EpochID{2}, ClaimUID: "claim-b"},
		"c": {State: "Cooling", Epoch: ids.EpochID{3}, ClaimUID: "claim-c"}, "e": {State: "Serving", Epoch: ids.EpochID{5}, ClaimUID: "claim-e"},
		"f": {State: "Available"}, "g": {State: "Quarantined", Epoch: ids.EpochID{7}, ClaimUID: "claim-g"}, "h": {State: "Retired"}}
	return blocks, held
}

// call is one established dialog on set of claim and epoch.
func call(set int32, claim string, epoch byte) v1alpha1.WitnessCount {
	return v1alpha1.WitnessCount{SetID: set, ClaimUID: claim, Epoch: ids.EpochID{epoch}.String(), Dialogs: 1, Established: 1}
}

func TestWitnessHoldsBackOnlyItsBlock(t *testing.T) {
	zero := v1alpha1.WitnessCount{SetID: 1, ClaimUID: "claim-a", Epoch: ids.EpochID{1}.String()}
	ended := zero
	ended.TerminalOutstanding = 1
	both := call(1, "claim-a", 1)
	both.TerminalOutstanding = 1
	for _, c := range []struct {
		name         string
		kind         RelaxKind
		target       string // a when empty
		counts       []v1alpha1.WitnessCount
		unattributed int64
		back, warn   bool
		quarantined  []string
		unstored     string // the block that AddBlock adds, to store Quarantined, and why
	}{
		{name: "no dialog"},
		{name: "a row of zero dialogs on the target", counts: []v1alpha1.WitnessCount{zero}},
		{name: "a call on another block", counts: []v1alpha1.WitnessCount{call(2, "claim-b", 2)}},
		{name: "a call on the target", counts: []v1alpha1.WitnessCount{call(1, "claim-a", 1)}, back: true,
			quarantined: []string{"a from Available for WitnessDialog"}},
		{name: "an ended call on the target without evidence of its end", counts: []v1alpha1.WitnessCount{ended}, back: true,
			quarantined: []string{"a from Available for WitnessDialog"}},
		{name: "a call and an ended call on the target", counts: []v1alpha1.WitnessCount{both}, back: true,
			quarantined: []string{"a from Available for WitnessDialog"}},
		{name: "calls on the target and on another block", counts: []v1alpha1.WitnessCount{call(2, "claim-b", 1), call(1, "claim-a", 1)},
			back: true, quarantined: []string{"a from Available for WitnessDialog", "b from Serving for WitnessMismatch"}},
		{name: "a call on an earlier epoch of another block", counts: []v1alpha1.WitnessCount{call(2, "claim-b", 1)},
			quarantined: []string{"b from Serving for WitnessMismatch"}},
		{name: "a call for another claim on another block", counts: []v1alpha1.WitnessCount{call(2, "claim-x", 2)},
			quarantined: []string{"b from Serving for WitnessMismatch"}},
		{name: "a call on a block its epoch no longer holds", counts: []v1alpha1.WitnessCount{call(3, "claim-c", 3)},
			quarantined: []string{"c from Cooling for WitnessMismatch"}},
		{name: "two calls on one block", counts: []v1alpha1.WitnessCount{call(2, "claim-b", 1), call(2, "claim-b", 8)},
			quarantined: []string{"b from Serving for WitnessMismatch"}},
		{name: "a call on a quarantined block", counts: []v1alpha1.WitnessCount{call(7, "claim-g", 6)}},
		{name: "a call on a retired block", counts: []v1alpha1.WitnessCount{call(8, "claim-h", 8)}},
		{name: "a dialog not attributed", unattributed: 1, back: true, warn: true},
		{name: "a call on a set of no block", counts: []v1alpha1.WitnessCount{call(9, "claim-b", 2)}, back: true, warn: true},
		{name: "a call on a block with no local record", counts: []v1alpha1.WitnessCount{call(4, "claim-d", 4)}, back: true, warn: true},
		{name: "a call on a set of two blocks", counts: []v1alpha1.WitnessCount{call(5, "claim-x", 5)}, back: true, warn: true},
		{name: "an initialization with a call on a block", kind: Init6, counts: []v1alpha1.WitnessCount{call(2, "claim-b", 1)},
			back: true, warn: true},
		// The block AddBlock adds is not in state.db yet (design L484).
		{name: "a call on the block to add", kind: AddBlock, target: "d", counts: []v1alpha1.WitnessCount{call(4, "claim-d", 4)},
			back: true, unstored: "d for WitnessDialog"},
		{name: "a call on another block, adding a block", kind: AddBlock, target: "d", counts: []v1alpha1.WitnessCount{call(2, "claim-b", 1)},
			quarantined: []string{"b from Serving for WitnessMismatch"}},
	} {
		var log bytes.Buffer
		var quarantined []string
		r := New(Config{Name: recordName, Log: slog.New(slog.NewTextHandler(&log, nil)),
			Quarantine: func(_ context.Context, block, from, reason string) error {
				quarantined = append(quarantined, block+" from "+from+" for "+reason)
				return nil
			}})
		blocks, held := witnessBlocks()
		w := v1alpha1.Witness{Counts: c.counts, Unattributed: c.unattributed}
		err := r.judge(t.Context(), cmp.Or(c.kind, Grant), cmp.Or(c.target, "a"), w, blocks, held)
		if (err != nil) != c.back || err != nil && !errors.Is(err, ErrRetry) {
			t.Errorf("%s: %v, want held back %v", c.name, err, c.back)
		}
		var unstored string
		if u, ok := errors.AsType[*UnstoredQuarantine](err); ok {
			unstored = u.Block + " for " + u.Reason
		}
		if unstored != c.unstored {
			t.Errorf("%s: to store Quarantined %q, want %q", c.name, unstored, c.unstored)
		}
		if warned := strings.Contains(log.String(), "level=WARN"); warned != c.warn {
			t.Errorf("%s: warned %v, want %v: %s", c.name, warned, c.warn, log.String())
		}
		if !slices.Equal(quarantined, c.quarantined) {
			t.Errorf("%s: quarantined %q, want %q", c.name, quarantined, c.quarantined)
		}
	}
}

// A record that gives one set to two blocks, a retired one too, holds the
// relaxation back on a Kamailio witness, whether or not it shows a dialog
// on the set. A witness of source none relaxes as before.
func TestWitnessSetOfTwoBlocks(t *testing.T) {
	for _, c := range []struct {
		name       string
		source     string
		retired    bool
		counts     []v1alpha1.WitnessCount
		back, warn bool
	}{
		{name: "no dialog", source: v1alpha1.WitnessSourceKamailio, back: true, warn: true},
		{name: "a retired block", source: v1alpha1.WitnessSourceKamailio, retired: true, back: true, warn: true},
		{name: "a call on the set", source: v1alpha1.WitnessSourceKamailio, counts: []v1alpha1.WitnessCount{call(2, "claim-x", 2)},
			back: true, warn: true},
		{name: "source none", source: v1alpha1.WitnessSourceNone},
	} {
		var log bytes.Buffer
		r := New(Config{Name: recordName, WitnessSource: c.source, Log: slog.New(slog.NewTextHandler(&log, nil))})
		blocks := []v1alpha1.BlockEntry{{Name: "a", KamailioSetID: 1}, {Name: "b", KamailioSetID: 2},
			{Name: "x", KamailioSetID: 2, Retired: c.retired}}
		err := r.judge(t.Context(), Grant, "a", v1alpha1.Witness{Counts: c.counts, ClosedSetIDs: []int32{1}}, blocks, nil)
		if (err != nil) != c.back || err != nil && !errors.Is(err, ErrRetry) {
			t.Errorf("%s: %v, want held back %v", c.name, err, c.back)
		}
		if warned := strings.Contains(log.String(), "level=WARN"); warned != c.warn {
			t.Errorf("%s: warned %v, want %v: %s", c.name, warned, c.warn, log.String())
		}
	}
}

// A Kamailio witness relaxes only when its read closed the target's set,
// or every set for an initialization, and never after a counter fault. A
// set left open holds the relaxation back with a warning; alone, it
// quarantines nothing.
func TestWitnessClosedSets(t *testing.T) {
	kamailio := v1alpha1.WitnessSourceKamailio
	for _, c := range []struct {
		name         string
		source       string
		kind         RelaxKind
		target       string
		closed       []int32
		counterFault bool
		counts       []v1alpha1.WitnessCount
		back         bool
		quarantined  []string
	}{
		{name: "the target's set closed", source: kamailio, closed: []int32{1}},
		{name: "another set closed", source: kamailio, closed: []int32{2}, back: true},
		{name: "the target's set open with a call on it", source: kamailio, closed: []int32{2},
			counts: []v1alpha1.WitnessCount{call(1, "claim-a", 1)}, back: true, quarantined: []string{"a"}},
		{name: "a counter fault", source: kamailio, closed: []int32{1}, counterFault: true, back: true},
		{name: "a counter fault on a target not in the record", source: kamailio, target: "z", closed: []int32{1, 2, 3},
			counterFault: true, back: true},
		{name: "an initialization with every set closed", source: kamailio, kind: Init6, closed: []int32{1, 2, 3}},
		{name: "an initialization with a retired block's set open", source: kamailio, kind: Init6, closed: []int32{1, 2}, back: true},
		{name: "source none", source: v1alpha1.WitnessSourceNone},
	} {
		var log bytes.Buffer
		var quarantined []string
		r := New(Config{Name: recordName, WitnessSource: c.source, Log: slog.New(slog.NewTextHandler(&log, nil)),
			Quarantine: func(_ context.Context, block, _, _ string) error {
				quarantined = append(quarantined, block)
				return nil
			}})
		blocks := []v1alpha1.BlockEntry{{Name: "a", KamailioSetID: 1}, {Name: "b", KamailioSetID: 2},
			{Name: "x", KamailioSetID: 3, Retired: true}}
		held := map[string]Holding{"a": {State: "Available"}, "b": {State: "Serving"}, "x": {State: "Retired"}}
		w := v1alpha1.Witness{ClosedSetIDs: c.closed, CounterFault: c.counterFault, Counts: c.counts}
		err := r.judge(t.Context(), cmp.Or(c.kind, Grant), cmp.Or(c.target, "a"), w, blocks, held)
		if (err != nil) != c.back || err != nil && !errors.Is(err, ErrRetry) {
			t.Errorf("%s: %v, want held back %v", c.name, err, c.back)
		}
		warning := fmt.Sprintf("counterFault=%v", c.counterFault)
		if warned := strings.Contains(log.String(), warning); warned != c.back {
			t.Errorf("%s: warned with %s %v, want %v: %s", c.name, warning, warned, c.back, log.String())
		}
		if !slices.Equal(quarantined, c.quarantined) {
			t.Errorf("%s: quarantined %q, want %q", c.name, quarantined, c.quarantined)
		}
	}
}

// A block the witness shows a foreign call on and that cannot be
// quarantined holds the relaxation back.
func TestWitnessQuarantineFails(t *testing.T) {
	r := New(Config{Quarantine: func(context.Context, string, string, string) error { return errors.New("disk full") }})
	blocks, held := witnessBlocks()
	w := v1alpha1.Witness{Counts: []v1alpha1.WitnessCount{call(2, "claim-b", 1)}}
	if err := r.judge(t.Context(), Grant, "a", w, blocks, held); !errors.Is(err, ErrRetry) {
		t.Errorf("%v, want ErrRetry", err)
	}
}

// Counts that repeat a (set, claim, epoch), or have dialogs without their
// states as an older controller writes them, are not used.
func TestWitnessCountsNotJudged(t *testing.T) {
	old := call(2, "claim-b", 2)
	old.Established = 0
	for name, counts := range map[string][]v1alpha1.WitnessCount{
		"a row twice":            {call(2, "claim-b", 2), call(2, "claim-b", 2)},
		"dialogs without states": {old},
	} {
		r, l, a := withAPI()
		blocks, held := witnessBlocks()
		a.history[0].Spec.Blocks, l.rec.held, a.counts = blocks, held, counts
		if _, err := r.witness(t.Context(), Grant, "a", ids.Nonce{5}); !errors.Is(err, ErrRetry) {
			t.Errorf("%s: %v, want ErrRetry", name, err)
		}
	}
}

func TestWitnessJudgedWithStateDB(t *testing.T) {
	for _, local := range []bool{true, false} {
		r, l, a := withAPI()
		blocks, held := witnessBlocks()
		a.history[0].Spec.Blocks = blocks
		if local {
			l.rec.held = held
		}
		a.counts = []v1alpha1.WitnessCount{call(2, "claim-b", 2)}
		if _, err := r.witness(t.Context(), Grant, "a", ids.Nonce{5}); (err == nil) != local {
			t.Errorf("block b in state.db %v: %v", local, err)
		}
	}
}

func TestWitnessRequestChecksBase(t *testing.T) {
	r, _, a := withAPI()
	a.history[0].Spec.Owners[1].MachineUUID = otherMachine
	if _, err := r.witness(t.Context(), Grant, "", ids.Nonce{5}); !errors.Is(err, ErrTable) || a.requests != 0 {
		t.Errorf("%d requests, %v", a.requests, err)
	}
}

func TestRelaxWritesIntentBeforeWitness(t *testing.T) {
	r, l, a := withAPI()
	var at []fakeRecord
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		at = append(at, l.record())
		return nil
	}
	in, eo, err := r.toBase(t.Context(), Grant, Body{Block: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(at) != 1 || len(at[0].intents) != 1 || at[0].intents[0].TxnID != in.TxnID || at[0].local != 6 {
		t.Fatalf("at the witness request: %+v", at)
	}
	if req := a.history[1].Status.WitnessRequest; req.Nonce != in.Witness.String() {
		t.Errorf("request %+v, intent %+v", req, in)
	}
	if eo.ResourceVersion != a.latest().ResourceVersion || in.BaseRV != eo.ResourceVersion {
		t.Errorf("base %s, intent %+v", eo.ResourceVersion, in)
	}
	if got := l.record().intents[0]; !reflect.DeepEqual(got, in) || got.State != Written {
		t.Errorf("stored %+v, want %+v", got, in)
	}

	// An intent abandoned while the witness is awaited gets no base.
	r, l, a = withAPI()
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.rec.intents[0].Abandoned = true
		return nil
	}
	if in, _, err := r.toBase(t.Context(), Grant, Body{Block: "b"}); !errors.Is(err, ErrRetry) || l.record().intents[0].BaseRV != "" {
		t.Errorf("abandoned intent %+v: %v", in, err)
	}
}

func TestWitnessStaleAfter5s(t *testing.T) {
	for _, c := range []struct {
		read time.Duration // before the Date of the base read
		ok   bool
	}{
		{0, true},
		{4 * time.Second, true},
		{4*time.Second + time.Nanosecond, false},
		{-time.Second, true},
		{-time.Second - time.Nanosecond, false}, // the clocks disagree
	} {
		r, _, a := withAPI()
		a.readTime = date.Add(-c.read)
		_, _, err := r.toBase(t.Context(), Grant, Body{Block: "b"})
		if (err == nil) != c.ok {
			t.Errorf("witness read %v before Date: %v, want ok %v", c.read, err, c.ok)
		}
	}
	// The error says how far apart the two clocks' times are.
	for read, want := range map[time.Duration]string{10 * time.Second: ", the end of the Date's second, 11s after it", -3 * time.Second: ", 3s after the base read"} {
		r, _, a := withAPI()
		a.readTime = date.Add(-read)
		if _, _, err := r.toBase(t.Context(), Grant, Body{Block: "b"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("witness read %v before Date: %v, want %q", read, err, want)
		}
	}
	// A transfer's initialization has no witness to be stale.
	r, l, a := withAPI()
	l.rec = fakeRecord{}
	a.history[0].Spec.Owners[1].Incarnation, r.Incarnation = 3, 3
	a.readTime = date.Add(-time.Hour)
	if _, _, err := r.toBase(t.Context(), Init7, Body{}); err != nil || a.requests != 0 {
		t.Errorf("init7: %d requests, %v", a.requests, err)
	}
}

// A witness read Ww before a base read at the start of the Date's second,
// by a clock ClockMargin behind, is fresh; one read earlier is not.
func TestClockMargin(t *testing.T) {
	if ClockMargin != time.Second {
		t.Errorf("ClockMargin %v, want 1s", ClockMargin)
	}
	for read, ok := range map[time.Time]bool{date.Add(-Ww - ClockMargin): true, date.Add(-Ww - ClockMargin - time.Nanosecond): false} {
		w := v1alpha1.Witness{ReadTime: read.Format(time.RFC3339Nano)}
		if err := witnessFresh(w, date); (err == nil) != ok {
			t.Errorf("witness read at %v, Date %v: %v, want ok %v", read, date, err, ok)
		}
	}
}

// await takes no witness that answers an earlier request of this node.
func TestWitnessOfEarlierRequest(t *testing.T) {
	r, _, a := withAPI()
	n, rv := ids.Nonce{6}, a.latest().ResourceVersion
	for _, answered := range []ids.Nonce{{5}, n} {
		st := a.latest().Status
		st.WitnessRequest = v1alpha1.WitnessRequest{Nonce: n.String()}
		st.Witness = v1alpha1.Witness{Nonce: answered.String(), Source: v1alpha1.WitnessSourceNone}
		a.put(st)
	}
	if w, err := r.await(t.Context(), n, rv); err != nil || w.Nonce != n.String() {
		t.Errorf("witness %+v, %v; want the one of %v", w, err, n)
	}
}

// Each relaxation asks for its witness under a nonce of its own.
func TestWitnessNonceIsNew(t *testing.T) {
	r, l, a := withAPI()
	seen := map[string]bool{"": true, ids.Nonce{}.String(): true}
	for range 2 {
		in, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.Update(func(tx Tx) error { return r.Commit(tx, in.TxnID) }); err != nil {
			t.Fatal(err)
		}
		n := a.latest().Status.WitnessRequest.Nonce
		if seen[n] {
			t.Fatalf("nonce %q again", n)
		}
		seen[n] = true
	}
}

// editedAPI edits the record once the witness of a request is written,
// before the relaxation reads its base.
type editedAPI struct {
	*fakeAPI
	edit func(*v1alpha1.EndpointOwnership)
}

func (a editedAPI) Watch(ctx context.Context, name, rv string) (<-chan *v1alpha1.EndpointOwnership, error) {
	a.edit(a.latest())
	return a.fakeAPI.Watch(ctx, name, rv)
}

// A relaxation checks the base that it read after the witness, and an
// initialization the only one that it reads. It sends no CAS on a refused
// base, and its intent does not stay open.
func TestBaseCheckedAfterWitness(t *testing.T) {
	for _, c := range []struct {
		name     string
		kind     RelaxKind
		edit     func(*v1alpha1.EndpointOwnership)
		versions int
	}{
		{"transferred", Grant, func(eo *v1alpha1.EndpointOwnership) {
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{MachineUUID: otherMachine, Incarnation: 3})
		}, 3},
		{"conflict", Grant, func(eo *v1alpha1.EndpointOwnership) {
			eo.Status.Conflicts = []v1alpha1.Conflict{{Reason: "Row10"}}
		}, 3},
		{"written already", Init7, nil, 1},
	} {
		r, l, a := withAPI()
		r.External = editedAPI{a, c.edit}
		_, err := r.Relax(t.Context(), c.kind, Body{Block: "b"}, nil)
		if !errors.Is(err, ErrTable) || len(a.history) != c.versions {
			t.Errorf("%s: %v, %d versions; want ErrTable and %d", c.name, err, len(a.history), c.versions)
		}
		for _, in := range l.record().intents {
			if !in.Abandoned {
				t.Errorf("%s: intent %+v is open", c.name, in)
			}
		}
	}
}
