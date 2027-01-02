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
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const testPod = "5d0e8a1c-2b3f-4c6d-9e7f-8a9b0c1d2e3f"

// testClaim is claim uid of testPod from a template in voip-demo, with
// testBlock allocated.
func testClaim(uid string) *resourceapi.ResourceClaim {
	c := &resourceapi.ResourceClaim{}
	c.UID, c.Namespace = types.UID(uid), "voip-demo"
	c.Annotations = map[string]string{resourceapi.PodResourceClaimAnnotation: "endpoint"}
	c.Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: "relay-1", UID: testPod}}
	c.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
		Results: []resourceapi.DeviceRequestAllocationResult{{Request: "endpoint", Driver: "dra.voip", Pool: "worker-a", Device: testBlock}},
	}}
	return c
}

// prepare prepares testUID's claim and returns its CDI device IDs.
func (tn *testNode) prepare(t *testing.T) ([]string, error) {
	t.Helper()
	return tn.prepareClaim(t, testClaim(testUID))
}

// prepareClaim prepares c and returns its CDI device IDs.
func (tn *testNode) prepareClaim(t *testing.T, c *resourceapi.ResourceClaim) ([]string, error) {
	t.Helper()
	res, err := tn.PrepareResourceClaims(context.Background(), []*resourceapi.ResourceClaim{c})
	if err != nil {
		t.Fatal(err)
	}
	r := res[c.UID]
	if r.Err != nil {
		return nil, r.Err
	}
	if len(r.Devices) != 1 || r.Devices[0].DeviceName != testBlock || r.Devices[0].PoolName != "worker-a" {
		t.Fatalf("devices %+v", r.Devices)
	}
	return r.Devices[0].CDIDeviceIDs, nil
}

// openGrant writes a grant intent of testUID on testBlock that got to st.
// One that was sent has an attempt, which the API shows.
func (tn *testNode) openGrant(t *testing.T, st reconcile.IntentState) reconcile.Intent {
	t.Helper()
	in := reconcile.Intent{TxnID: ids.TxnID{7}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID, PodUID: testPod}}
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		if err := tx.SetGens(1, 0); err != nil {
			return err
		}
		if err := tx.WriteIntent(in); err != nil {
			return err
		}
		if st != reconcile.Written {
			w, err := tx.NextWriteID()
			if err != nil {
				return err
			}
			if err := tx.AddAttempt(in.TxnID, w); err != nil {
				return err
			}
			in.Attempts = []ids.WriteID{w}
			tn.api.eo.Status.TxnID, tn.api.eo.Status.WriteID = in.TxnID.String(), w.String()
		}
		in.State = st
		return tx.ChangeIntent(in)
	})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// grantFilesOnDisk reads testUID's files from disk.
func (tn *testNode) grantFilesOnDisk() (endpoint, cdi []byte, err error) {
	endpoint, err = os.ReadFile(filepath.Join(tn.Claims, testUID, files.EndpointName))
	if err != nil {
		return nil, nil, err
	}
	cdi, err = os.ReadFile(filepath.Join(tn.CDI, files.CDIFileName(testUID)))
	return endpoint, cdi, err
}

// checkGranted fails t unless testBlock is Prepared for testUID, with its
// files on disk, the grant recorded and no intent open.
func (tn *testNode) checkGranted(t *testing.T, name string) {
	t.Helper()
	if b := tn.block(t); b.State != "Prepared" || b.ClaimUID != testUID || b.PodUID != testPod || b.CDIID != files.CDIID(testUID) {
		t.Errorf("%s: block %+v", name, b)
	}
	if _, _, err := tn.grantFilesOnDisk(); err != nil {
		t.Errorf("%s: %v", name, err)
	}
	err := tn.Ledger.update(context.Background(), func(tx *ledgerTx) error {
		if e, ok, err := tx.tx.Claim(state.Granted, testUID); err != nil || !ok || e.Block != testBlock {
			t.Errorf("%s: granted %+v, %v, %v", name, e, ok, err)
		}
		all, err := tx.Intents()
		if slices.ContainsFunc(all, func(in reconcile.Intent) bool { return !in.Abandoned }) {
			t.Errorf("%s: intents %+v after the commit", name, all)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFillGrantCommits(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	if ok, err := tn.fillGrant(context.Background(), in); !ok || err != nil {
		t.Fatalf("fillGrant = %v, %v", ok, err)
	}
	tn.checkGranted(t, "fillGrant")
}

// A grant of an abandoned intent or of a revoked claim writes no file.
func TestFillGrantClosed(t *testing.T) {
	for _, c := range []struct {
		name  string
		close func(tx *ledgerTx, in reconcile.Intent) error
	}{
		{"abandoned", func(tx *ledgerTx, in reconcile.Intent) error { return tx.Abandon(in.TxnID) }},
		{"revoked", func(tx *ledgerTx, _ reconcile.Intent) error {
			_, err := tx.tx.AddClaim(state.Revoked, testUID, state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourceUnprepare})
			return err
		}},
	} {
		tn := newTestNode(t)
		in := tn.openGrant(t, reconcile.Confirmed)
		if err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error { return c.close(tx, in) }); err != nil {
			t.Fatal(err)
		}
		if ok, err := tn.fillGrant(t.Context(), in); ok || err != nil {
			t.Errorf("%s: fillGrant = %v, %v; want false, nil", c.name, ok, err)
		}
		if left, err := os.ReadDir(tn.Claims); err != nil || len(left) != 0 {
			t.Errorf("%s: claim directories %v, %v; want none", c.name, left, err)
		}
		if left, err := os.ReadDir(tn.CDI); err != nil || len(left) != 0 {
			t.Errorf("%s: CDI files %v, %v; want none", c.name, left, err)
		}
		if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" {
			t.Errorf("%s: block %s held by %q, want Available without a claim", c.name, b.State, b.ClaimUID)
		}
	}
}

// Files read back that differ from the stored ones do not commit.
func TestCommitGrantOtherFiles(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	stored, ok, err := tn.intentFiles(t.Context(), in)
	if !ok || err != nil {
		t.Fatalf("intentFiles = %v, %v", ok, err)
	}
	for _, back := range []state.GrantFiles{{Endpoint: stored.Endpoint}, {CDI: stored.CDI}} {
		if ok, err := tn.commitGrant(t.Context(), in, back); ok || err == nil || !strings.Contains(err.Error(), "read back differ") {
			t.Errorf("commitGrant = %v, %v; want the files refused", ok, err)
		}
		if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" {
			t.Errorf("block %s held by %q, want Available without a claim", b.State, b.ClaimUID)
		}
	}
}

// An intent abandoned while its files were written does not commit.
func TestCommitGrantAbandoned(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.Abandon(in.TxnID) }); err != nil {
		t.Fatal(err)
	}
	if ok, err := tn.commitGrant(context.Background(), in, state.GrantFiles{}); ok || err != nil {
		t.Errorf("commitGrant = %v, %v; want false, nil", ok, err)
	}
	if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" || tn.log.Len() != 0 {
		t.Errorf("block %+v, events %q", b, tn.log.String())
	}
}

// The CAS of a grant took effect, or is found to have: the files are
// written and the grant commits (design L238).
func TestPrepareSameUIDOpenIntent(t *testing.T) {
	for _, st := range []reconcile.IntentState{reconcile.Confirmed, reconcile.Sent} {
		tn := newTestNode(t)
		tn.openGrant(t, st)
		name := fmt.Sprintf("intent state %d", st)
		if ids, err := tn.prepare(t); err != nil || !slices.Equal(ids, []string{files.CDIID(testUID)}) {
			t.Fatalf("%s: CDI IDs %v, %v", name, ids, err)
		}
		tn.checkGranted(t, name)
	}
}

// publishing makes Prepare's publication record the taint of each block
// as the node would publish it.
func (tn *testNode) publishing() map[string]string {
	taints := map[string]string{}
	tn.publishTainted = func(ctx context.Context, _ string) error {
		var entries []publish.Entry
		if err := tn.Ledger.update(ctx, func(tx *ledgerTx) (err error) { entries, _, _, err = tn.entries(tx, onAnyHost); return err }); err != nil {
			return err
		}
		for _, d := range publish.Resources(tn.NodeName, entries).Pools[tn.NodeName].Slices[0].Devices {
			taints[d.Name] = ""
			for _, x := range d.Taints {
				taints[d.Name] = x.Value
			}
		}
		return nil
	}
	return taints
}

// startTwo starts a node on testEO with a second block, both Available,
// and returns the second block's name.
func startTwo(t *testing.T) (*testNode, string) {
	t.Helper()
	tn := newStartNode(t)
	b := grow(t, &tn.api.eo, 20512, 1)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	return tn, endpoint.DeviceName(b)
}

// A Prepare on a record in step with state.db publishes the other block
// Available, without a taint.
func TestPreparePublishesOtherAvailable(t *testing.T) {
	tn, other := startTwo(t)
	taints := tn.publishing()
	if _, err := tn.prepare(t); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	want := map[string]string{testBlock: "Prepared", other: ""}
	if !maps.Equal(taints, want) {
		t.Errorf("published taints %v, want %v", taints, want)
	}
}

// publishTwo is startTwo after a round that published testBlock Available
// and the other block Cooling, which is Available since.
func publishTwo(t *testing.T) (*testNode, *publication, string, taintsPlugin) {
	t.Helper()
	tn, other := startTwo(t)
	taints := taintsPlugin{}
	pb, kube := publisher(t, tn, taints)
	tn.publishTaints = func(ctx context.Context) error { return pb.taint(ctx, tn.Node) }
	if err := tn.commitBlockState(t.Context(), other, to("Cooling")); err != nil {
		t.Fatal(err)
	}
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Fatal(err)
	}
	if err := tn.commitBlockState(t.Context(), other, to("Available")); err != nil {
		t.Fatal(err)
	}
	return tn, pb, other, taints
}

// publishAvailable is startTwo after a round that published both blocks
// Available.
func publishAvailable(t *testing.T) (*testNode, *publication, string, taintsPlugin) {
	t.Helper()
	tn, other := startTwo(t)
	taints := taintsPlugin{}
	pb, kube := publisher(t, tn, taints)
	tn.publishTaints = func(ctx context.Context) error { return pb.taint(ctx, tn.Node) }
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Fatal(err)
	}
	if want := (taintsPlugin{testBlock: "", other: ""}); !maps.Equal(taints, want) {
		t.Fatalf("published taints %v, want %v", taints, want)
	}
	return tn, pb, other, taints
}

// republish publishes tn's blocks in full, as a round does.
func (pb *publication) republish(t *testing.T, tn *testNode) {
	t.Helper()
	pb.mu.Lock()
	defer pb.mu.Unlock()
	if _, _, err := pb.update(t.Context(), tn.Node, pb.uid); err != nil {
		t.Fatal(err)
	}
}

// unlist takes block off the record's list.
func (tn *testNode) unlist(block string) {
	eo := tn.record()
	eo.Spec.Blocks = slices.DeleteFunc(eo.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == block })
	tn.restore(eo)
}

// A Prepare that cannot check the record publishes the other, Available
// block Frozen. Only a full publication after a check takes the taint away.
func TestPrepareRecordUnreadPublishesFrozen(t *testing.T) {
	tn, pb, other, taints := publishAvailable(t)
	tn.publishTainted = func(ctx context.Context, block string) error { return pb.prepared(ctx, tn.Node, block) }
	if err := tn.grant(t.Context(), reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID, PodUID: testPod}); err != nil {
		t.Fatal(err)
	}
	tn.api.getErrs = 1
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("Prepare = %v, want a retry", err)
	}
	want := taintsPlugin{testBlock: "Prepared", other: "Frozen"}
	if !maps.Equal(taints, want) {
		t.Errorf("published taints %v, want %v", taints, want)
	}
	if _, _, _, _, err := tn.judge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := pb.taint(t.Context(), tn.Node); err != nil || !maps.Equal(taints, want) {
		t.Errorf("published taints %v after a check, %v; want %v", taints, err, want)
	}
	pb.republish(t, tn)
	if want := (taintsPlugin{testBlock: "Prepared", other: ""}); !maps.Equal(taints, want) {
		t.Errorf("published taints %v in full, want %v", taints, want)
	}
}

// A Prepare refused because the record does not list the block, or retires
// it, publishes it Frozen, until RetireBlocks finds it offered again.
func TestPrepareNotOfferedPublishesFrozen(t *testing.T) {
	for why, take := range map[string]func(*testNode){
		"does not list block": func(tn *testNode) { tn.unlist(testBlock) },
		"is retired":          func(tn *testNode) { tn.retireBlock(testBlock) },
	} {
		t.Run(why, func(t *testing.T) {
			tn, pb, other, taints := publishAvailable(t)
			eo := tn.record()
			take(tn)
			if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), why) {
				t.Fatalf("Prepare = %v, want %q", err, why)
			}
			if want := (taintsPlugin{testBlock: "Frozen", other: ""}); !maps.Equal(taints, want) {
				t.Errorf("published taints %v, want %v", taints, want)
			}
			tn.restore(eo)
			if err := tn.RetireBlocks(t.Context()); err != nil {
				t.Fatal(err)
			}
			pb.republish(t, tn)
			if want := (taintsPlugin{testBlock: "", other: ""}); !maps.Equal(taints, want) {
				t.Errorf("published taints %v once offered again, want %v", taints, want)
			}
		})
	}
}

// A Prepare that stops as the record has a conflict publishes the Available
// blocks Frozen, until a check of the record finds it settled.
func TestPrepareOnConflictPublishesFrozen(t *testing.T) {
	for _, left := range []bool{false, true} {
		t.Run(fmt.Sprintf("grant left open %t", left), func(t *testing.T) {
			tn, pb, other, taints := publishAvailable(t)
			if left {
				tn.api.lostCAS = 1
				if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
					t.Fatalf("Prepare = %v, want %v", err, reconcile.ErrUnknown)
				}
			}
			eo := tn.record()
			if err := tn.addConflict(t.Context(), 1, "DuplicateIdentity"); err != nil {
				t.Fatal(err)
			}
			if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrTable) {
				t.Fatalf("Prepare = %v, want %v", err, reconcile.ErrTable)
			}
			if want := (taintsPlugin{testBlock: "Frozen", other: "Frozen"}); !maps.Equal(taints, want) {
				t.Errorf("published taints %v, want %v", taints, want)
			}
			tn.restore(eo)
			if err := tn.reconcileRound(t.Context()); err != nil {
				t.Fatal(err)
			}
			pb.republish(t, tn)
			if want := (taintsPlugin{testBlock: "", other: ""}); !maps.Equal(taints, want) {
				t.Errorf("published taints %v after a round, want %v", taints, want)
			}
		})
	}
}

// retireBlock has the record retire block.
func (tn *testNode) retireBlock(block string) {
	eo := tn.record()
	for i, b := range eo.Spec.Blocks {
		eo.Spec.Blocks[i].Retired = b.Retired || b.Name == block
	}
	tn.restore(eo)
}

// A full publication has a block that the record does not offer Frozen as
// soon as the record is checked, before RetireBlocks compares the blocks.
func TestPublishNotOfferedBeforeRetireBlocks(t *testing.T) {
	for _, c := range []struct {
		name  string
		check func(*testing.T, *testNode, *publication)
		want  string // the taint of testBlock
	}{
		{"Prepare", func(t *testing.T, tn *testNode, pb *publication) {
			tn.publishTainted = func(context.Context, string) error { pb.republish(t, tn); return nil }
			tn.mustPrepare(t)
		}, "Prepared"},
		{"round", func(t *testing.T, tn *testNode, pb *publication) {
			if err := tn.reconcileRound(t.Context()); err != nil {
				t.Fatal(err)
			}
			tn.api.getErrs = 1
			if err := tn.RetireBlocks(t.Context()); err == nil {
				t.Fatal("RetireBlocks read the record")
			}
			pb.republish(t, tn)
		}, ""},
	} {
		for how, take := range map[string]func(*testNode, string){"not listed": (*testNode).unlist, "retired": (*testNode).retireBlock} {
			t.Run(c.name+" "+how, func(t *testing.T) {
				tn, pb, other, taints := publishAvailable(t)
				take(tn, other)
				c.check(t, tn, pb)
				if want := (taintsPlugin{testBlock: c.want, other: "Frozen"}); !maps.Equal(taints, want) {
					t.Errorf("published taints %v, want %v", taints, want)
				}
			})
		}
	}
}

// A Prepare whose kubelet gives up while the grant commits fails with its
// block published Prepared. The other block keeps its taint.
func TestFailedPreparePublishesTaint(t *testing.T) {
	tn, pb, other, taints := publishTwo(t)
	tn.publishTainted = func(ctx context.Context, block string) error { return pb.prepared(ctx, tn.Node, block) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	boottime := tn.Boottime
	tn.Boottime = func() int64 { cancel(); return boottime() }
	c := testClaim(testUID)
	res, err := tn.PrepareResourceClaims(ctx, []*resourceapi.ResourceClaim{c})
	if err != nil || !errors.Is(res[c.UID].Err, context.Canceled) {
		t.Fatalf("Prepare = %v, %v; want %v", res[c.UID].Err, err, context.Canceled)
	}
	if b := tn.block(t); b.State != "Prepared" || b.ClaimUID != testUID {
		t.Errorf("block %s held by %q, want Prepared by %s", b.State, b.ClaimUID, testUID)
	}
	if want := (taintsPlugin{testBlock: "Prepared", other: "Cooling"}); !maps.Equal(taints, want) {
		t.Errorf("published taints %v, want %v", taints, want)
	}
}

// Before the first publication no taint is published on its own.
func TestTaintBeforeFirstPublication(t *testing.T) {
	tn, _ := startTwo(t)
	taints := taintsPlugin{"none": "published"}
	pb, _ := publisher(t, tn, taints)
	if err := pb.taint(t.Context(), tn.Node); err != nil || taints["none"] == "" {
		t.Errorf("taint: %v, published %v; want nothing published", err, taints)
	}
}

// The publication of the taints leaves a block that state.db does not hold
// as it was, and returns the error of a plugin that refuses it.
func TestPublishTaints(t *testing.T) {
	tn, pb, other, taints := publishTwo(t)
	tn.mustPrepare(t)
	const gone = "ep-0123456789abcdef01234567"
	e := pb.entries[0]
	e.Name, e.State = gone, "Cooling"
	pb.entries = append(pb.entries, e)
	if err := pb.taint(t.Context(), tn.Node); err != nil {
		t.Fatal(err)
	}
	if want := (taintsPlugin{testBlock: "Prepared", other: "Cooling", gone: "Cooling"}); !maps.Equal(taints, want) {
		t.Errorf("published taints %v, want %v", taints, want)
	}
	refusing, _ := publisher(t, tn, refusingPlugin{})
	pb.p = refusing.p
	if err := tn.commitBlockState(t.Context(), testBlock, to("Starting")); err != nil {
		t.Fatal(err)
	}
	if err := pb.taint(t.Context(), tn.Node); !errors.Is(err, errRefused) {
		t.Errorf("taint: %v, want %v", err, errRefused)
	}
}

// refusingPlugin is a Plugin that refuses each publication.
type refusingPlugin struct{}

var errRefused = errors.New("publication refused")

func (refusingPlugin) PublishResources(context.Context, resourceslice.DriverResources) error {
	return errRefused
}
func (refusingPlugin) Stop() {}

// A Prepare that cannot check state.db against the record, or finds the
// record to initialize after a transfer, publishes nothing and is retried.
func TestPrepareUncheckedPublishesNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*testNode)
	}{
		{"record unread", func(tn *testNode) { tn.api.getErrs = 1 }},
		{"record gone", func(tn *testNode) { tn.api.gone = true }},
		{"transfer", func(tn *testNode) {
			tn.api.eo.Spec.Owners = append(tn.api.eo.Spec.Owners, v1alpha1.Owner{MachineUUID: testMachine, NodeName: tn.NodeName, Incarnation: 2})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn, _ := startTwo(t)
			tn.mustPrepare(t)
			taints := tn.publishing()
			c.setup(tn)
			if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) {
				t.Errorf("Prepare = %v, want a retry", err)
			}
			if len(taints) != 0 {
				t.Errorf("published %v, want nothing", taints)
			}
		})
	}
}

// A grant intent whose CAS never went out is abandoned, and the claim
// is granted under a new one.
func TestPrepareAbandonsUnsentIntent(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Written)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	tn.checkGranted(t, "after the unsent intent")
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if abandoned, err := tx.Abandoned(testRecord, in.TxnID); err != nil || !abandoned {
			t.Errorf("unsent intent abandoned %v, %v", abandoned, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// prepared grants testBlock to testUID through a confirmed intent.
func (tn *testNode) prepared(t *testing.T) {
	t.Helper()
	tn.openGrant(t, reconcile.Confirmed)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
}

// setBlock changes testBlock's state, and revokes testUID if asked.
func (tn *testNode) setBlock(t *testing.T, st string, revoke bool) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if revoke {
			e := state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourceUnprepare}
			if _, err := tx.AddClaim(state.Revoked, testUID, e); err != nil {
				return err
			}
		}
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State = st
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A held claim gets the same CDI device again, its missing files written
// back from the stored bytes (design L237).
func TestPrepareReplaySameCDI(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	ep, cdi, err := tn.grantFilesOnDisk()
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{"Prepared", "Starting", "Serving", "Draining"} {
		tn.setBlock(t, st, false)
		if err := os.Remove(filepath.Join(tn.CDI, files.CDIFileName(testUID))); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(tn.Claims, testUID, files.EndpointName)); err != nil {
			t.Fatal(err)
		}
		ids, err := tn.prepare(t)
		if err != nil || !slices.Equal(ids, []string{files.CDIID(testUID)}) {
			t.Fatalf("%s: CDI IDs %v, %v", st, ids, err)
		}
		if ep2, cdi2, err := tn.grantFilesOnDisk(); err != nil || string(ep2) != string(ep) || string(cdi2) != string(cdi) {
			t.Errorf("%s: files back %v, same bytes %v", st, err, string(ep2) == string(ep) && string(cdi2) == string(cdi))
		}
	}
}

// A held claim whose block went on, or that was unprepared, is refused
// and its files are not written back (design L237, L239).
func TestPrepareSameUIDQuarantinedOrEnded(t *testing.T) {
	for _, c := range []struct {
		state  string
		revoke bool
		reason string
	}{
		{"Quarantined", false, "is Quarantined"},
		{"Cleaning", false, "is Cleaning"},
		{"Cooling", false, "is Cooling"},
		{"Prepared", true, ClaimRevoked},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		tn.setBlock(t, c.state, c.revoke)
		if err := os.Remove(filepath.Join(tn.CDI, files.CDIFileName(testUID))); err != nil {
			t.Fatal(err)
		}
		if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s, revoked %v: Prepare = %v, want %q", c.state, c.revoke, err, c.reason)
		}
		if _, _, err := tn.grantFilesOnDisk(); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s, revoked %v: CDI spec written back: %v", c.state, c.revoke, err)
		}
	}
}

func TestRejectReasonConstants(t *testing.T) {
	for got, want := range map[string]string{ClaimRevoked: "ClaimRevoked", BlockHeld: "BlockHeld", BlockNotAvailable: "BlockNotAvailable",
		BlockOtherAuthority: "BlockOtherAuthority"} {
		if got != want {
			t.Errorf("reason %q, want %q", got, want)
		}
	}
}

// Item 2 of Prepare (design L241 to L244): a claim that holds no block is
// checked before any grant and refused for good on any of these.
func TestPrepareClaimChecks(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*resourceapi.ResourceClaim)
		want   string
	}{
		{"uppercase UID", func(c *resourceapi.ResourceClaim) { c.UID = types.UID(strings.ToUpper(testUID)) }, "lowercase canonical UUID"},
		{"UID of 0x02 keys", func(c *resourceapi.ResourceClaim) { c.UID = "claim-1" }, "lowercase canonical UUID"},
		{"namespace not managed", func(c *resourceapi.ResourceClaim) { c.Namespace = "default" }, "not managed"},
		{"no pod-claim-name", func(c *resourceapi.ResourceClaim) { c.Annotations = nil }, "not a Pod's claim"},
		{"extended resource", func(c *resourceapi.ResourceClaim) {
			c.Annotations[resourceapi.ExtendedResourceClaimAnnotation] = "true"
		}, "not a Pod's claim"},
		{"two consumers", func(c *resourceapi.ResourceClaim) {
			c.Status.ReservedFor = append(c.Status.ReservedFor, c.Status.ReservedFor[0])
		}, "not reserved for one Pod"},
		{"no consumer", func(c *resourceapi.ResourceClaim) { c.Status.ReservedFor = nil }, "not reserved for one Pod"},
		{"not a Pod", func(c *resourceapi.ResourceClaim) { c.Status.ReservedFor[0].Resource = "jobs" }, "not reserved for one Pod"},
		{"pods of another API group", func(c *resourceapi.ResourceClaim) { c.Status.ReservedFor[0].APIGroup = "example.com" }, "not reserved for one Pod"},
		{"two allocated devices", func(c *resourceapi.ResourceClaim) {
			r := c.Status.Allocation.Devices.Results[0]
			r.Driver, r.Device = "gpu.example.com", "gpu-0"
			c.Status.Allocation.Devices.Results = append(c.Status.Allocation.Devices.Results, r)
		}, "not one allocated device"},
		{"admin access", func(c *resourceapi.ResourceClaim) {
			c.Status.Allocation.Devices.Results[0].AdminAccess = new(false)
		}, "admin access"},
		{"tolerations", func(c *resourceapi.ResourceClaim) {
			c.Status.Allocation.Devices.Results[0].Tolerations = []resourceapi.DeviceToleration{{Key: "dra.voip/state"}}
		}, "tolerations"},
	} {
		tn := newTestNode(t)
		claim := testClaim(testUID)
		c.change(claim)
		if _, err := tn.prepareClaim(t, claim); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Prepare = %v, want a final %q", c.name, err, c.want)
		}
	}
	// A claim that passes them is granted.
	if _, err := newTestNode(t).prepare(t); err != nil {
		t.Errorf("Prepare = %v", err)
	}
}

// The node keeps every claim UID it granted, revoked or saw retired; none
// is granted again, whatever came first (design L243, L244).
func TestPrepareRejectsUIDHistory(t *testing.T) {
	for _, c := range []struct {
		bucket state.ClaimBucket
		entry  state.ClaimEntry
		want   string
	}{
		{state.Granted, state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourcePrepare}, "granted a block before"},
		{state.Revoked, state.ClaimEntry{Source: state.SourceUnprepare}, ClaimRevoked},
		{state.Revoked, state.ClaimEntry{Source: state.SourceClearHolder}, ClaimRevoked},
		{state.Retired, state.ClaimEntry{Source: state.SourceOwners}, "retired"},
	} {
		tn := newTestNode(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			_, err := tx.AddClaim(c.bucket, testUID, c.entry)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tn.prepare(t); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Prepare = %v, want a final %q", c.entry.Source, err, c.want)
		}
	}
}

// noIntent fails t if the record has an intent or testBlock is not
// Available.
func (tn *testNode) noIntent(t *testing.T, name string) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		open, err := tx.Intents(testRecord)
		if len(open) != 0 {
			t.Errorf("%s: intents %+v", name, open)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" {
		t.Errorf("%s: block %s held by %q", name, b.State, b.ClaimUID)
	}
}

// onEvent runs f on the first event of kind.
type onEvent struct {
	kind string
	once *sync.Once
	f    func()
}

func (w onEvent) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"kind":"`+w.kind+`"`)) {
		w.once.Do(w.f)
	}
	return len(p), nil
}

// A grant abandoned after its files are read back and before its commit
// is not answered as prepared.
func TestPrepareAbandonedBeforeCommit(t *testing.T) {
	tn := newTestNode(t)
	tn.Events = events.New(onEvent{"read-back", new(sync.Once), func() {
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			open, err := tx.Intents(testRecord)
			for _, in := range open {
				if err := tx.Abandon(testRecord, in.TxnID, 1); err != nil {
					return err
				}
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}}, testUID, 0, func() (int64, int64) { return 0, 0 })
	if ids, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("Prepare with its grant abandoned before the commit = %v, %v; want ErrRetry", ids, err)
	}
}

// Items 6 and 7 of Prepare (design L248, L249): a relaxation grants the
// block, with at most the 8 API requests of decision 8, and the files are
// written before the commit.
func TestPrepareGrants(t *testing.T) {
	tn := newTestNode(t)
	if ids, err := tn.prepare(t); err != nil || !slices.Equal(ids, []string{files.CDIID(testUID)}) {
		t.Fatalf("CDI IDs %v, %v", ids, err)
	}
	tn.checkGranted(t, "grant")
	if tn.api.requests > 8 {
		t.Errorf("%d API requests, want at most 8", tn.api.requests)
	}
	log := tn.log.String()
	if i, j := strings.Index(log, `"kind":"read-back"`), strings.Index(log, `"to":"Prepared"`); i < 0 || j < i {
		t.Errorf("events %q, want the files read back before the commit", log)
	}
}

func TestPrepareLocalIPAbsent(t *testing.T) {
	tn := newTestNode(t)
	tn.Addresses = func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("10.77.0.12")}, nil }
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), "on no interface") {
		t.Errorf("Prepare = %v, want ErrRetry for the localIP", err)
	}
	tn.noIntent(t, "localIP absent")
}

// A node without the block's media counter, as before its table is
// loaded, refuses the grant.
func TestPrepareMediaCounterAbsent(t *testing.T) {
	tn := newTestNode(t)
	tn.Media = func(_ context.Context, block string) (MediaCount, error) {
		if block != testBlock {
			t.Errorf("counter of %s", block)
		}
		return MediaCount{}, nftcount.ErrNotFound
	}
	_, err := tn.prepare(t)
	if !errors.Is(err, reconcile.ErrRetry) || !errors.Is(err, nftcount.ErrNotFound) || !strings.Contains(err.Error(), "media-"+testBlock) {
		t.Errorf("Prepare = %v, want ErrRetry wrapping nftcount.ErrNotFound and naming media-%s", err, testBlock)
	}
	tn.noIntent(t, "media counter absent")
}

// A kubelet that gave up gets no intent; one that gives up after the CAS
// does not stop the files and the commit (decision 8, T_post).
func TestPrepareCanceledCtx(t *testing.T) {
	tn := newTestNode(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := tn.PrepareResourceClaims(ctx, []*resourceapi.ResourceClaim{testClaim(testUID)})
	if err != nil || !errors.Is(res[types.UID(testUID)].Err, context.Canceled) {
		t.Errorf("canceled Prepare = %+v, %v", res, err)
	}
	tn.noIntent(t, "canceled before")
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	tn.api.onCAS = cancel
	res, err = tn.PrepareResourceClaims(ctx, []*resourceapi.ResourceClaim{testClaim(testUID)})
	if err != nil || res[types.UID(testUID)].Err != nil {
		t.Fatalf("Prepare canceled at the CAS = %+v, %v", res, err)
	}
	tn.checkGranted(t, "canceled at the CAS")
}

// Without R and T_post left, no intent is written; a claim that holds its
// block is answered all the same.
func TestPrepareRemainingTime(t *testing.T) {
	tn := newTestNode(t)
	ctx, cancel := context.WithTimeout(context.Background(), reconcile.R)
	defer cancel()
	res, err := tn.PrepareResourceClaims(ctx, []*resourceapi.ResourceClaim{testClaim(testUID)})
	if err != nil || !errors.Is(res[types.UID(testUID)].Err, reconcile.ErrRetry) {
		t.Fatalf("Prepare with %v left = %+v, %v", reconcile.R, res, err)
	}
	tn.noIntent(t, "short ctx")
	tn.prepared(t)
	res, err = tn.PrepareResourceClaims(ctx, []*resourceapi.ResourceClaim{testClaim(testUID)})
	if err != nil || res[types.UID(testUID)].Err != nil {
		t.Errorf("replay with %v left = %+v, %v", reconcile.R, res, err)
	}
}

// The revocation is checked again in the transaction of the intent: an
// Unprepare that comes after item 2 stops the grant.
func TestGrantRechecksRevocation(t *testing.T) {
	tn := newTestNode(t)
	tn.Addresses = func() ([]netip.Addr, error) {
		tn.setBlock(t, "Available", true)
		return []netip.Addr{netip.MustParseAddr("10.77.0.11")}, nil
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), ClaimRevoked) {
		t.Errorf("Prepare = %v, want %s", err, ClaimRevoked)
	}
	tn.noIntent(t, "revoked before the intent")
}

// The transaction of the intent checks the overlap again: a block that
// overlaps and stopped being Available meanwhile refuses the grant.
func TestGrantRechecksOverlap(t *testing.T) {
	tn := newTestNode(t)
	def := strings.Split("dra-voip-block-v2,realm=lab,localIP=10.77.0.11,advertisedIP=10.77.0.11,"+
		"media=udp:20100-20199,gateIngress=udp:10.77.0.11:25003,relayBackend=tcp:127.0.0.1:26003,kamailioSetID=2,authority=dra", ",")
	tn.Addresses = func() ([]netip.Addr, error) {
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.AddBlock(testRecord, state.BlockRecord{Def: def, State: "Cooling", StateBootID: testUID})
		})
		return []netip.Addr{netip.MustParseAddr("10.77.0.11")}, err
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Errorf("Prepare = %v, want refused for the overlap", err)
	}
	tn.noIntent(t, "overlap after the first check")
}

// Item 3 of Prepare (design L245): a block held by another claim, whether
// that claim is still on the API or not, may be let go.
func TestPrepareExclusive(t *testing.T) {
	tn := newTestNode(t)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.ClaimUID = "Starting", testPod
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), BlockHeld) {
		t.Errorf("Prepare = %v, want a retryable %s", err, BlockHeld)
	}
	if !strings.Contains(tn.log.String(), BlockHeld) {
		t.Errorf("events %q, want the reason", tn.log.String())
	}
}

// The rest of item 3 (design L245): another block of the record whose
// ports overlap holds them unless it is Available or retired clean; a
// retired gateIngress stays taken.
func TestPrepareOverlap(t *testing.T) {
	const media = "media=udp:20100-20199,gateIngress=udp:10.77.0.11:25003"
	for _, c := range []struct {
		name, ports, state string
		clean, refused     bool
	}{
		{"Cooling", media, "Cooling", false, true},
		{"Available", media, "Available", false, false},
		{"retired clean", media, "Retired", true, false},
		{"retired from Quarantined", media, "Retired", false, true},
		{"retired clean, same gateIngress", "media=udp:30000-30099,gateIngress=udp:10.77.0.11:25001", "Retired", true, true},
		{"Cooling, other ports", "media=udp:30000-30099,gateIngress=udp:10.77.0.11:25003", "Cooling", false, false},
	} {
		tn := newTestNode(t)
		def := strings.Split("dra-voip-block-v2,realm=lab,localIP=10.77.0.11,advertisedIP=10.77.0.11,"+
			c.ports+",relayBackend=tcp:127.0.0.1:26003,kamailioSetID=2,authority=dra", ",")
		b := state.BlockRecord{Def: def, State: c.state, StateBootID: testUID, RetiredClean: c.clean}
		if c.state == "Retired" {
			b.RetiredFrom = map[bool]string{true: "Cooling", false: "Quarantined"}[c.clean]
		}
		if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBlock(testRecord, b) }); err != nil {
			t.Fatal(err)
		}
		_, err := tn.prepare(t)
		if refused := errors.Is(err, reconcile.ErrRetry) && strings.Contains(err.Error(), "overlaps"); refused != c.refused || !refused && err != nil {
			t.Errorf("%s: Prepare = %v, want refused %v", c.name, err, c.refused)
		}
	}
}

// Item 4 of Prepare (design L246): only an Available block is granted, so
// a second Prepare after a forced delete finds the block taken.
func TestPrepareNotAvailable(t *testing.T) {
	for _, st := range state.BlockStates {
		if st == "Available" {
			continue
		}
		tn := newTestNode(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State = st
				if st == "Retired" {
					b.RetiredFrom = "Available"
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tn.prepare(t); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), BlockNotAvailable) {
			t.Errorf("%s: Prepare = %v, want %s", st, err, BlockNotAvailable)
		}
		err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			if open, err := tx.Intents(testRecord); err != nil || len(open) != 0 {
				t.Errorf("%s: intents %+v, %v", st, open, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Item 5 of Prepare (design L247): a socket on the block's ports stops
// the grant; a scan that says nothing for sure asks to come again.
func TestPrepareScan(t *testing.T) {
	sock := func(p sockdiag.Proto, addr string, inode uint64) sockdiag.Dump {
		return sockdiag.Dump{Complete: true, Sockets: []sockdiag.Socket{{Proto: p, Local: netip.MustParseAddrPort(addr), Inode: inode}}}
	}
	for _, c := range []struct {
		name  string
		dumps map[sockdiag.Proto]sockdiag.Dump
		retry bool // false: granted, unless want
		want  string
	}{
		{"media", map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: sock(sockdiag.UDP, "10.77.0.11:20100", 9)}, false, "media"},
		{"media on 0.0.0.0", map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: sock(sockdiag.UDP, "0.0.0.0:20255", 9)}, false, "media"},
		{"gateIngress", map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: sock(sockdiag.UDP, "10.77.0.11:25001", 9)}, false, "gateIngress"},
		{"relayBackend", map[sockdiag.Proto]sockdiag.Dump{sockdiag.TCP: sock(sockdiag.TCP, "127.0.0.1:26001", 9)}, false, "relayBackend"},
		{"orphan", map[sockdiag.Proto]sockdiag.Dump{sockdiag.TCP: sock(sockdiag.TCP, "127.0.0.1:26001", 0)}, true, "relayBackend"},
		{"incomplete", map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {}}, true, "media"},
		{"incomplete, media", map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Sockets: sock(sockdiag.UDP, "10.77.0.11:20100", 9).Sockets}}, false, "media"},
		{"other IP", map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: sock(sockdiag.UDP, "10.77.0.12:20100", 9)}, false, ""},
		{"TCP on a media port", map[sockdiag.Proto]sockdiag.Dump{sockdiag.TCP: sock(sockdiag.TCP, "10.77.0.11:20100", 9)}, false, ""},
	} {
		tn := newTestNode(t)
		tn.dumps = c.dumps
		_, err := tn.prepare(t)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: Prepare = %v, want a grant", c.name, err)
		case c.want != "" && (err == nil || errors.Is(err, reconcile.ErrRetry) != c.retry || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: Prepare = %v, want %q, retry %v", c.name, err, c.want, c.retry)
		}
	}
}

// Each scan of Prepare asks only for the sockets that may collide with one
// listener.
func TestPrepareScanAsksForBlockPorts(t *testing.T) {
	type ask struct {
		p           sockdiag.Proto
		bind        netip.Addr
		first, last uint16
	}
	var got []ask
	n := &Node{DumpPorts: func(_ context.Context, p sockdiag.Proto, bind netip.Addr, first, last uint16) (sockdiag.Dump, error) {
		got = append(got, ask{p, bind, first, last})
		return sockdiag.Dump{Complete: true}, nil
	}}
	ip, lo := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("127.0.0.1")
	b := endpoint.Block{LocalIP: ip, MediaFirst: 20000, MediaLast: 20255,
		GateIngress:  endpoint.Listener{Transport: "UDP", BindIP: ip, Port: 25001},
		RelayBackend: endpoint.Listener{Transport: "TCP", BindIP: lo, Port: 26001}}
	if err := n.noSockets(t.Context(), b); err != nil {
		t.Fatalf("noSockets: %v", err)
	}
	want := []ask{{sockdiag.UDP, ip, 20000, 20255}, {sockdiag.UDP, ip, 25001, 25001}, {sockdiag.TCP, lo, 26001, 26001}}
	if !slices.Equal(got, want) {
		t.Errorf("asked %v, want %v", got, want)
	}
}

// requireDiag skips when the sock_diag modules are not loaded: a dump
// would make the kernel load them. CI runners may load them.
func requireDiag(t *testing.T) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		return
	}
	for _, m := range []string{"inet_diag", "udp_diag", "tcp_diag"} {
		if _, err := os.Stat("/sys/module/" + m); err != nil {
			t.Skipf("kernel module %s is not loaded: %v", m, err)
		}
	}
}

// lockScanPorts keeps the scan tests of another run of this package on the
// host waiting until t ends, since they may bind the same ports.
func lockScanPorts(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(publishWait); ; time.Sleep(10 * time.Millisecond) {
		l, err := net.Listen("unix", "@dra-voip-node-test-scan-ports")
		if err == nil {
			t.Cleanup(func() { _ = l.Close() })
			return
		}
		if !errors.Is(err, unix.EADDRINUSE) || time.Now().After(deadline) {
			t.Fatalf("lock of the scan ports: %v", err)
		}
	}
}

// freeMedia returns the first of 256 UDP ports in a row that no IPv4
// socket on the host holds.
func freeMedia(t *testing.T) uint16 {
	t.Helper()
	// The media ranges of addBlockOf from set 24 on: above the tests'
	// gateIngress and relayBackend ports, below the ephemeral range.
	for first := 26144; first <= 32767-255; first += 256 {
		n := 0
		for ; n < 256; n++ {
			c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: first + n})
			if err != nil {
				break
			}
			_ = c.Close()
		}
		if n == 256 {
			return uint16(first)
		}
	}
	t.Fatal("each range of 256 UDP ports from 26144 to 32543 has one in use")
	return 0
}

// bindUDP binds n UDP sockets on ip, on free ports from first to last,
// and returns their ports.
func bindUDP(t *testing.T, ip netip.Addr, n int, first, last uint16) []uint16 {
	t.Helper()
	var ports []uint16
	for p := first; len(ports) < n && p <= last; p++ {
		c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, p)))
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = c.Close() })
		ports = append(ports, p)
	}
	if len(ports) < n {
		t.Fatalf("bound %d of %d sockets on %v", len(ports), n, ip)
	}
	return ports
}

// Many sockets of another address on a block's media ports do not keep
// Prepare from granting the block.
func TestPrepareScanIgnoresOtherAddress(t *testing.T) {
	requireDiag(t)
	lockScanPorts(t)
	ip, first := netip.MustParseAddr("127.77.0.1"), freeMedia(t)
	b := endpoint.Block{LocalIP: ip, MediaFirst: first, MediaLast: first + 255,
		GateIngress:  endpoint.Listener{Transport: "UDP", BindIP: ip, Port: 25001},
		RelayBackend: endpoint.Listener{Transport: "TCP", BindIP: ip, Port: 26001}}
	bindUDP(t, netip.MustParseAddr("127.77.0.2"), 12, b.MediaFirst, b.MediaLast)
	n := &Node{Dump: sockdiag.Read, DumpPorts: sockdiag.ReadPorts}
	if err := n.noSockets(t.Context(), b); err != nil {
		t.Errorf("noSockets: %v", err)
	}
	// A socket on 0.0.0.0 still holds the range.
	p := bindUDP(t, netip.IPv4Unspecified(), 1, b.MediaFirst, b.MediaLast)
	if err := n.noSockets(t.Context(), b); err == nil || errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("noSockets with 0.0.0.0:%d = %v, want a bound socket", p[0], err)
	}
}

// bindV6Only binds a socket of p on [::]:port with IPV6_V6ONLY; others may
// share the port. A TCP socket listens.
func bindV6Only(t *testing.T, p sockdiag.Proto, port uint16) error {
	t.Helper()
	typ, opt := unix.SOCK_DGRAM, unix.SO_REUSEADDR
	if p == sockdiag.TCP {
		typ, opt = unix.SOCK_STREAM, unix.SO_REUSEPORT
	}
	fd, err := unix.Socket(unix.AF_INET6, typ|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 1); err != nil {
		t.Fatal(err)
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, opt, 1); err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrInet6{Port: int(port)}); err != nil || p != sockdiag.TCP {
		return err
	}
	return unix.Listen(fd, 1)
}

// Sockets on [::] with IPV6_V6ONLY do not collide with a block, and
// however many there are, the checks of Prepare still decide.
func TestPrepareScanV6Only(t *testing.T) {
	requireDiag(t)
	lockScanPorts(t)
	ip, first := netip.MustParseAddr("127.77.0.1"), freeMedia(t)
	b := endpoint.Block{LocalIP: ip, MediaFirst: first, MediaLast: first + 255,
		GateIngress:  endpoint.Listener{Transport: "UDP", BindIP: ip, Port: 25001},
		RelayBackend: endpoint.Listener{Transport: "TCP", BindIP: ip, Port: 26001}}
	n := &Node{Dump: sockdiag.Read, DumpPorts: sockdiag.ReadPorts}
	t.Run("media", func(t *testing.T) {
		bound := 0
		for p := b.MediaFirst; bound < 12 && p <= b.MediaLast; p++ {
			if bindV6Only(t, sockdiag.UDP, p) == nil {
				bound++
			}
		}
		if err := n.noSockets(t.Context(), b); bound < 12 || err != nil {
			t.Errorf("noSockets with %d media sockets: %v", bound, err)
		}
	})
	t.Run("relayBackend", func(t *testing.T) {
		for range 12 {
			if err := bindV6Only(t, sockdiag.TCP, b.RelayBackend.Port); err != nil {
				t.Skipf("port %d: %v", b.RelayBackend.Port, err)
			}
		}
		if err := n.noSockets(t.Context(), b); err != nil {
			t.Errorf("noSockets: %v", err)
		}
	})
	// A holder of gateIngress is still found among them.
	t.Run("gateIngress", func(t *testing.T) {
		port := b.GateIngress.Port
		bindUDP(t, ip, 1, port, port)
		for range 12 {
			if err := bindV6Only(t, sockdiag.UDP, port); err != nil {
				t.Fatal(err)
			}
		}
		s, err := n.occupied(t.Context(), ip, sockdiag.UDP, port, port)
		if live, ok := s.Periodic(); err != nil || !ok || len(live) != 1 {
			t.Errorf("%d live, ok %t, %v; want one", len(live), ok, err)
		}
	})
}

// When the answer for a port is not complete, a live socket refuses the
// block, whether that answer or the full dump shows it.
func TestPrepareScanKeepsShownSocket(t *testing.T) {
	ip := netip.MustParseAddr("10.77.0.11")
	b := endpoint.Block{LocalIP: ip, MediaFirst: 20000, MediaLast: 20255,
		GateIngress:  endpoint.Listener{Transport: "UDP", BindIP: ip, Port: 25001},
		RelayBackend: endpoint.Listener{Transport: "TCP", BindIP: ip, Port: 26001}}
	for _, port := range []uint16{20100, 25001, 26001} {
		for _, inFull := range []bool{false, true} {
			shown := func(p sockdiag.Proto, show bool) []sockdiag.Socket {
				if !show {
					return nil
				}
				return []sockdiag.Socket{{Proto: p, Local: netip.AddrPortFrom(ip, port), Inode: 9}}
			}
			n := &Node{
				Dump: func(_ context.Context, p sockdiag.Proto) (sockdiag.Dump, error) {
					return sockdiag.Dump{Complete: true, Sockets: shown(p, inFull)}, nil
				},
				DumpPorts: func(_ context.Context, p sockdiag.Proto, _ netip.Addr, first, last uint16) (sockdiag.Dump, error) {
					if port < first || port > last {
						return sockdiag.Dump{Complete: true}, nil
					}
					return sockdiag.Dump{Sockets: shown(p, !inFull)}, nil
				},
			}
			if err := n.noSockets(t.Context(), b); err == nil || errors.Is(err, reconcile.ErrRetry) {
				t.Errorf("port %d, in the full dump %t: noSockets = %v, want a bound socket", port, inFull, err)
			}
		}
	}
}
