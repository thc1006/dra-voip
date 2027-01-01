//go:build linux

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

package node

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// grownEO is testEO with a second block of 256 media ports from media,
// the next gateIngress and relayBackend ports and set ID 2. It returns
// the block.
func grownEO(t *testing.T, media int64) (v1alpha1.EndpointOwnership, endpoint.Block) {
	t.Helper()
	eo := testEO()
	return eo, grow(t, &eo, media, 1)
}

// grow appends to eo a block like its first, with 256 media ports from
// media and its gateIngress and relayBackend ports and set ID k higher.
func grow(t *testing.T, eo *v1alpha1.EndpointOwnership, media int64, k int32) endpoint.Block {
	t.Helper()
	e := eo.Spec.Blocks[0]
	e.MediaFirst, e.MediaLast = media, media+255
	e.GateIngress.Port, e.RelayBackend.Port, e.KamailioSetID = e.GateIngress.Port+k, e.RelayBackend.Port+k, e.KamailioSetID+k
	b, _ := endpoint.ParseBlockEntry(eo.Spec, e)
	e.Name = endpoint.DeviceName(b)
	if _, err := endpoint.ParseBlockEntry(eo.Spec, e); err != nil {
		t.Fatal(err)
	}
	eo.Spec.Blocks = append(eo.Spec.Blocks, e)
	return b
}

// stored reads block name of testRecord.
func (tn *testNode) stored(t *testing.T, name string) (state.BlockRecord, bool) {
	t.Helper()
	var b state.BlockRecord
	var ok bool
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
		b, ok, err = tx.Block(testRecord, name)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b, ok
}

// A block the record gains is Available after a relaxation, once.
func TestAddBlocksAddsListedBlock(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	name := endpoint.DeviceName(b)
	tn.api.eo.Spec = eo.Spec
	if err := tn.AddBlocks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, ok := tn.stored(t, name); !ok || got.State != "Available" || got.StateBootID != testUID {
		t.Errorf("block %s: %+v, stored %v; want Available in boot %s", name, got, ok, testUID)
	}
	if st := tn.api.eo.Status; st.Generation != 1 || st.TxnID == "" {
		t.Errorf("record at generation %d, txnID %q; want 1 with the relaxation's", st.Generation, st.TxnID)
	}
	want := `"kind":"block-state","data":{"block":"` + name + `","from":"","to":"Available"}`
	if !strings.Contains(tn.log.String(), want) {
		t.Errorf("events %q, want %s", tn.log.String(), want)
	}
	tn.noIntent(t, "after the block was added")
	writes := len(tn.api.history)
	if err := tn.AddBlocks(context.Background()); err != nil || len(tn.api.history) != writes {
		t.Errorf("second round: %v, %d status writes; want none", err, len(tn.api.history)-writes)
	}
}

// A block whose witness shows a call on its set is stored Quarantined
// for WitnessDialog instead of added, with its BlockQuarantine (design
// L484), and is not tried again.
func TestAddBlockWitnessDialog(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	name := endpoint.DeviceName(b)
	tn.api.eo.Spec = eo.Spec
	tn.api.counts = []v1alpha1.WitnessCount{{SetID: eo.Spec.Blocks[1].KamailioSetID, ClaimUID: "claim-x", Epoch: ids.EpochID{9}.String(),
		Dialogs: 1, Established: 1}}
	before := tn.localGen(t)
	if err := tn.AddBlocks(context.Background()); err == nil {
		t.Fatal("AddBlocks added a block the witness shows a call on")
	}
	if got, ok := tn.stored(t, name); !ok || got.State != "Quarantined" {
		t.Fatalf("block %s: %+v, stored %v; want Quarantined", name, got, ok)
	}
	if len(tn.bqs.objs) != 1 {
		t.Fatalf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if s := bq.Spec; s.Block != name || s.Reason != "WitnessDialog" || s.BlockState != "Available" {
			t.Errorf("BlockQuarantine of %s for %s from %s, want %s for WitnessDialog from Available", s.Block, s.Reason, s.BlockState, name)
		}
	}
	stored := `"kind":"block-state","data":{"block":"` + name + `","from":"","to":"Quarantined"}`
	if n := strings.Count(tn.log.String(), stored); n != 1 {
		t.Errorf("%d block-state events to Quarantined, want 1", n)
	}
	if gen := tn.api.eo.Status.Generation; gen != 0 {
		t.Errorf("record at generation %d, want no relaxation", gen)
	}
	if open := tn.intents(t); len(open) != 0 {
		t.Errorf("intents not abandoned: %+v", open)
	}
	// The relaxation's intent took one generation; the quarantine, a
	// tightening to sync to the record, takes the next.
	if after := tn.localGen(t); after != before+2 {
		t.Errorf("localGen %d, want %d", after, before+2)
	}
	writes := len(tn.api.history)
	if err := tn.AddBlocks(context.Background()); err != nil || len(tn.api.history) > writes+1 {
		t.Errorf("second round: %v, %d status writes; want no new relaxation", err, len(tn.api.history)-writes)
	}
	// A block stored already is left as it is.
	if err := tn.storeQuarantined(t.Context(), b, "WitnessDialog"); err != nil || len(tn.bqs.objs) != 1 || strings.Count(tn.log.String(), stored) != 1 {
		t.Errorf("stored again: %v, %d BlockQuarantines, events %q; want no change", err, len(tn.bqs.objs), tn.log.String())
	}
}

// A SIGTERM during the witness does not keep the new block from being
// stored Quarantined.
func TestAddBlockWitnessDialogCanceled(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	tn.api.counts = []v1alpha1.WitnessCount{{SetID: eo.Spec.Blocks[1].KamailioSetID, ClaimUID: "claim-x", Epoch: ids.EpochID{9}.String(),
		Dialogs: 1, Established: 1}}
	ctx, cancel := context.WithCancel(context.Background())
	tn.api.onRequest = cancel
	err := tn.AddBlocks(ctx)
	if _, ok := errors.AsType[*reconcile.UnstoredQuarantine](err); !ok {
		t.Errorf("AddBlocks: %v, want an UnstoredQuarantine", err)
	}
	if got, ok := tn.stored(t, endpoint.DeviceName(b)); !ok || got.State != "Quarantined" || len(tn.bqs.objs) != 1 {
		t.Errorf("block %+v, stored %v, %d BlockQuarantines; want Quarantined with 1", got, ok, len(tn.bqs.objs))
	}
}

// A new block that could not be stored Quarantined is stored so by a later
// round, also after a restart and when the next witness shows no dialog.
func TestAddBlockWitnessDialogStoredLater(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	name := endpoint.DeviceName(b)
	tn.api.eo.Spec = eo.Spec
	tn.api.counts = []v1alpha1.WitnessCount{{SetID: eo.Spec.Blocks[1].KamailioSetID, ClaimUID: "claim-x", Epoch: ids.EpochID{9}.String(),
		Dialogs: 1, Established: 1}}
	tn.Ledger.Mirror = t.TempDir()
	tn.api.onRequest = func() { tn.Ledger.frozen = time.Now().Add(time.Hour) }
	if err := tn.AddBlocks(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("AddBlocks while commits fail: %v, want ErrRetry", err)
	}
	tn.api.onRequest, tn.api.counts, tn.Ledger.frozen = nil, nil, time.Time{}
	tn.unstored = tn.noted(t)
	if err := tn.RetryQuarantines(t.Context()); err != nil {
		t.Errorf("RetryQuarantines before the block is stored: %v", err)
	}
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Errorf("AddBlocks: %v", err)
	}
	if got, ok := tn.stored(t, name); !ok || got.State != "Quarantined" || len(tn.bqs.objs) != 1 {
		t.Errorf("block %+v, stored %v, %d BlockQuarantines; want Quarantined with 1", got, ok, len(tn.bqs.objs))
	}
	if len(tn.unstored) != 0 || len(tn.noted(t)) != 0 {
		t.Errorf("reasons kept %v, noted %v; want none", tn.unstored, tn.noted(t))
	}
	for _, bq := range tn.bqs.objs {
		if s := bq.Spec; s.Reason != "WitnessDialog" || s.BlockState != "Available" {
			t.Errorf("BlockQuarantine for %s from %s, want WitnessDialog from Available", s.Reason, s.BlockState)
		}
	}
}

// A BlockQuarantine that cannot be created once the new block is stored
// Quarantined comes from a later sync, and the block is not relaxed
// even when the next witness shows no dialog.
func TestAddBlockWitnessDialogBQLater(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	name := endpoint.DeviceName(b)
	tn.api.eo.Spec = eo.Spec
	tn.api.counts = []v1alpha1.WitnessCount{{SetID: eo.Spec.Blocks[1].KamailioSetID, ClaimUID: "claim-x", Epoch: ids.EpochID{9}.String(),
		Dialogs: 1, Established: 1}}
	tn.bqs.err = errors.New("etcdserver: request timed out")
	if err := tn.AddBlocks(context.Background()); err == nil {
		t.Fatal("AddBlocks added a block the witness shows a call on")
	}
	if got, ok := tn.stored(t, name); !ok || got.State != "Quarantined" || len(tn.bqs.objs) != 0 {
		t.Fatalf("block %+v, stored %v, %d BlockQuarantines; want Quarantined without one yet", got, ok, len(tn.bqs.objs))
	}
	tn.bqs.err, tn.api.counts = nil, nil
	gen := tn.api.eo.Status.Generation
	if err := errors.Join(tn.SyncBlockQuarantines(context.Background()), tn.AddBlocks(context.Background())); err != nil {
		t.Fatal(err)
	}
	if got, _ := tn.stored(t, name); got.State != "Quarantined" || len(tn.bqs.objs) != 1 || tn.api.eo.Status.Generation != gen {
		t.Errorf("block %s, %d BlockQuarantines, generation %d; want Quarantined with 1 and no relaxation", got.State, len(tn.bqs.objs),
			tn.api.eo.Status.Generation)
	}
}

// localGen reads the local generation of tn's record.
func (tn *testNode) localGen(t *testing.T) uint64 {
	t.Helper()
	var local uint64
	err := tn.Ledger.update(context.Background(), func(tx *ledgerTx) (err error) {
		local, _, err = tx.Gens()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return local
}

// A block retired by the time its base is read again is not added, nor
// does one the base lists unretired go to Retired.
func TestAddBlockRetiredAtBase(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	eo.Spec.Blocks[1].Retired = true
	tn.api.eo.Spec = eo.Spec
	err := tn.addBlock(context.Background(), b)
	if err == nil || !strings.Contains(err.Error(), "unretired") {
		t.Errorf("addBlock = %v, want refused as retired", err)
	}
	if _, ok := tn.stored(t, endpoint.DeviceName(b)); ok || tn.api.eo.Status.Generation != 0 {
		t.Errorf("block stored %v, record at generation %d; want neither", ok, tn.api.eo.Status.Generation)
	}
	tn.api.eo.Spec.Blocks[1].Retired = false
	err = tn.relaxNew(t.Context(), b, true)
	if _, ok := tn.stored(t, endpoint.DeviceName(b)); ok || err == nil || !strings.Contains(err.Error(), "no longer lists") {
		t.Errorf("relaxNew of a block listed unretired = %v, stored %t; want refused", err, ok)
	}
	err = tn.Ledger.update(context.Background(), func(tx *ledgerTx) error {
		all, err := tx.Intents()
		if slices.ContainsFunc(all, func(in reconcile.Intent) bool { return !in.Abandoned }) {
			t.Errorf("intents %+v after the refused relaxation, want it abandoned", all)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A block that collides with a stored one, or whose ports a socket holds
// or a scan does not show, is not added; a clean retirement frees media.
func TestAddBlockHeldBack(t *testing.T) {
	done := sockdiag.Dump{Complete: true}
	for _, c := range []struct {
		name           string
		media          int64
		retired, clean bool // testBlock
		udp            sockdiag.Dump
		added          bool
		collides       bool // gets a BlockNotPublished Event
	}{
		{"socket on its media", 20256, false, false, gateDump("10.77.0.11:20300", 77), false, false},
		{"scan incomplete", 20256, false, false, sockdiag.Dump{}, false, false},
		{"media of testBlock", 20128, false, false, done, false, true},
		{"media of testBlock, retired unclean", 20128, true, false, done, false, true},
		{"media of testBlock, retired clean", 20128, true, true, done, true, false},
	} {
		tn := newTestNode(t)
		eo, b := grownEO(t, c.media)
		tn.api.eo.Spec = eo.Spec
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: c.udp}
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(r *state.BlockRecord) error {
				if c.retired {
					r.State, r.RetiredFrom, r.RetiredClean = "Retired", "Available", c.clean
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		err = tn.AddBlocks(context.Background())
		if _, ok := tn.stored(t, endpoint.DeviceName(b)); ok != c.added || (err == nil) != c.added {
			t.Errorf("%s: AddBlocks = %v, block stored %v; want stored %v", c.name, err, ok, c.added)
		}
		if gen := tn.api.eo.Status.Generation; c.added != (gen == 1) {
			t.Errorf("%s: record at generation %d", c.name, gen)
		}
		if got := tn.nodeEvents(t, "BlockNotPublished"); c.collides != (len(got) == 1 && strings.Contains(got[0], endpoint.DeviceName(b))) {
			t.Errorf("%s: BlockNotPublished Events %q, want one naming %s: %v", c.name, got, endpoint.DeviceName(b), c.collides)
		}
	}
}

// A block with a port that the node's metrics listener holds is neither
// added nor published, and the other blocks are.
func TestMetricsListenerHoldsBlock(t *testing.T) {
	eo, b := grownEO(t, 20256)
	added := endpoint.DeviceName(b)
	for _, c := range []struct {
		name, addr, held string
	}{
		{"an Available block's relayBackend", "127.0.0.1:26001", testBlock},
		{"a new block's relayBackend", "127.0.0.1:26002", added},
		{"TCP on a media port", "10.77.0.11:20100", ""},
	} {
		tn := newTestNode(t)
		tn.api.eo.Spec = eo.Spec
		a := netip.MustParseAddrPort(c.addr)
		tn.Metrics = []endpoint.HostListener{{Name: "metrics", Transport: "TCP", BindIP: a.Addr(), Port: a.Port()}}
		if err := tn.AddBlocks(t.Context()); errors.Is(err, errCollides) != (c.held == added) {
			t.Errorf("%s: AddBlocks: %v", c.name, err)
		}
		var got []string
		for _, d := range tn.publishedDevices(t) {
			got = append(got, d.Name)
		}
		for _, name := range []string{testBlock, added} {
			if slices.Contains(got, name) != (name != c.held) {
				t.Errorf("%s: published %q, want all but %q", c.name, got, c.held)
			}
		}
		events := tn.nodeEvents(t, "BlockNotPublished")
		if want := c.held != ""; want != (len(events) == 1 && strings.Contains(events[0], c.held+" collides")) {
			t.Errorf("%s: BlockNotPublished Events %q, want one naming %q: %v", c.name, events, c.held, want)
		}
	}
}

// linuxLimits are the port sysctls of a host that nobody configured.
var linuxLimits = endpoint.NodeFacts{Ephemeral: endpoint.PortRange{First: 32768, Last: 60999}, UnprivilegedPortStart: 1024}

// A block with a port that a sysctl of the host keeps from the relays is
// neither published nor added, and a BlockNotPublished Event names the
// block, the sysctl and its value. The other block is published.
func TestPortSysctlHoldsBlock(t *testing.T) {
	eo, b := grownEO(t, 20256)
	added := endpoint.DeviceName(b)
	port := func(p uint16) []endpoint.PortRange { return []endpoint.PortRange{{First: p, Last: p}} }
	for _, c := range []struct {
		name   string
		limits endpoint.NodeFacts
		held   string
		want   string
	}{
		{"defaults", linuxLimits, "", ""},
		{"new block's media", endpoint.NodeFacts{Ephemeral: endpoint.PortRange{First: 20511, Last: 25000}}, added, "media: " + added + " with ip_local_port_range 20511-25000"},
		{"new block's relayBackend", endpoint.NodeFacts{Reserved: port(26002)}, added, "relayBackend: " + added + " with ip_local_reserved_ports 26002-26002"},
		{"Available block's gateIngress", endpoint.NodeFacts{Reserved: port(25001)}, testBlock, "gateIngress: " + testBlock + " with ip_local_reserved_ports 25001-25001"},
		{"Available block's media", endpoint.NodeFacts{UnprivilegedPortStart: 20001}, testBlock, "media: " + testBlock + " with ip_unprivileged_port_start 20001"},
	} {
		tn := newTestNode(t)
		tn.api.eo.Spec = eo.Spec
		tn.PortLimits = func() (endpoint.NodeFacts, error) { return c.limits, nil }
		if err := tn.AddBlocks(t.Context()); errors.Is(err, errCollides) != (c.held == added) {
			t.Errorf("%s: AddBlocks: %v", c.name, err)
		}
		var got []string
		for _, d := range tn.publishedDevices(t) {
			got = append(got, d.Name)
		}
		for _, name := range []string{testBlock, added} {
			if slices.Contains(got, name) != (name != c.held) {
				t.Errorf("%s: published %q, want all but %q", c.name, got, c.held)
			}
		}
		events := tn.nodeEvents(t, "BlockNotPublished")
		if (c.held != "") != (len(events) == 1) || len(events) == 1 && !strings.Contains(events[0], c.want) {
			t.Errorf("%s: BlockNotPublished Events %q, want %q", c.name, events, c.want)
		}
	}
}

// An Available block is Frozen while the port sysctls cannot be read, and
// AddBlocks returns why, without a BlockNotPublished Event.
func TestPortSysctlsUnread(t *testing.T) {
	tn := newTestNode(t)
	tn.PortLimits = func() (endpoint.NodeFacts, error) { return endpoint.NodeFacts{}, errors.New("too many open files") }
	d := tn.publishedDevices(t)
	if len(d) != 1 || len(d[0].Taints) == 0 || d[0].Taints[0].Value != "Frozen" || !tn.unread.Load() {
		t.Errorf("published %+v, unread %v; want one Frozen device and true", d, tn.unread.Load())
	}
	if err := tn.AddBlocks(t.Context()); err == nil || !strings.Contains(err.Error(), "too many open files") {
		t.Errorf("AddBlocks: %v, want the failed read", err)
	}
	if got := tn.nodeEvents(t, "BlockNotPublished"); len(got) != 0 {
		t.Errorf("BlockNotPublished Events %q for a block that is published", got)
	}
}

// nodeEvents returns the messages of the Events with reason on tn's Node.
func (tn *testNode) nodeEvents(t *testing.T, reason string) []string {
	t.Helper()
	list, err := tn.kube.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range list.Items {
		if ev.Reason == reason && ev.InvolvedObject.Name == tn.NodeName {
			out = append(out, ev.Message)
		}
	}
	return out
}

// A block held back holds back only the later blocks that collide with
// it.
func TestAddBlocksLaterHeldBack(t *testing.T) {
	tn := newTestNode(t)
	eo := testEO()
	a := grow(t, &eo, 20256, 1)
	overlaps := grow(t, &eo, 20384, 2)
	apart := grow(t, &eo, 20768, 3)
	tn.api.eo.Spec = eo.Spec
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:20300", 77)}
	err := tn.AddBlocks(context.Background())
	for _, c := range []struct {
		name string
		b    endpoint.Block
		want bool
	}{{"socket on its media", a, false}, {"overlaps it", overlaps, false}, {"apart", apart, true}} {
		if _, ok := tn.stored(t, endpoint.DeviceName(c.b)); ok != c.want {
			t.Errorf("%s: stored %v, want %v (AddBlocks = %v)", c.name, ok, c.want, err)
		}
	}
	if err == nil || !strings.Contains(err.Error(), "waits") {
		t.Errorf("AddBlocks = %v, want the socket and the overlapping block's wait", err)
	}
	if got := tn.nodeEvents(t, "BlockNotPublished"); len(got) != 1 || !strings.Contains(got[0], endpoint.DeviceName(overlaps)) {
		t.Errorf("BlockNotPublished Events %q, want one naming %s", got, endpoint.DeviceName(overlaps))
	}
}

// A start abandons a relaxation that took effect on a new block whose
// quarantine is still to be stored. A later round stores the block so.
func TestStartAbandonsAddOfQuarantined(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	eo, b := grownEO(t, 20256)
	name := endpoint.DeviceName(b)
	tn.api.eo.Spec.Blocks = eo.Spec.Blocks
	tn.api.lostCAS = 1
	if err := tn.AddBlocks(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	tn.unstored = map[string]string{name: "WitnessDialog"}
	err := errors.Join(tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()), tn.AddBlocks(t.Context()))
	if got, ok := tn.stored(t, name); err != nil || !ok || got.State != "Quarantined" {
		t.Errorf("start and round: %v, block %+v, stored %v; want Quarantined", err, got, ok)
	}
	var reasons []string
	for _, bq := range tn.bqs.objs {
		reasons = append(reasons, bq.Spec.Reason)
	}
	if !slices.Equal(reasons, []string{"WitnessDialog"}) {
		t.Errorf("BlockQuarantines %q, want one, WitnessDialog", reasons)
	}
	if other := tn.block(t).State; other != "Available" {
		t.Errorf("%s is %s, want Available", testBlock, other)
	}
	if open := tn.openIntents(t); len(open) != 0 {
		t.Errorf("open intents %+v, want none", open)
	}
}

// An added block's relaxation whose CAS answer was lost is settled by the
// next round, instead of holding the record.
func TestAddBlockAfterLostCAS(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	tn.api.lostCAS = 1
	ctx := context.Background()
	if err := tn.AddBlocks(ctx); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	err := errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.FinishCooling(ctx), tn.AddBlocks(ctx))
	if got, ok := tn.stored(t, endpoint.DeviceName(b)); err != nil || !ok || got.State != "Available" {
		t.Errorf("next round: %v, block %+v, stored %v; want Available", err, got, ok)
	}
	tn.noIntent(t, "after the next round")
}

// An added block whose CAS answer was lost, and which the record retires
// before the next round, is stored Retired from Available, clean, as a
// retirement from Available is; the record relaxes again.
func TestAddBlockRetiredAfterLostCAS(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	tn.api.lostCAS = 1
	ctx := context.Background()
	if err := tn.AddBlocks(ctx); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	eo.Spec.Blocks[1].Retired = true
	tn.api.eo.Spec = eo.Spec
	tn.api.put(tn.api.eo.Status)
	err := errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.FinishCooling(ctx), tn.AddBlocks(ctx))
	if got, ok := tn.stored(t, endpoint.DeviceName(b)); err != nil || got.State != "Retired" || got.RetiredFrom != "Available" || !got.RetiredClean {
		t.Errorf("next round: %v, block %+v, stored %v; want Retired clean from Available", err, got, ok)
	}
	tn.noIntent(t, "after the next round")
	later := grow(t, &eo, 20768, 2)
	tn.api.eo.Spec = eo.Spec
	err = tn.AddBlocks(ctx)
	if got, ok := tn.stored(t, endpoint.DeviceName(later)); err != nil || got.State != "Available" {
		t.Errorf("later block: %v, block %+v, stored %v; want Available", err, got, ok)
	}
}
