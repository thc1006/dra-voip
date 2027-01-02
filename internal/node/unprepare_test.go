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
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// unprepare unprepares claim uid and returns its result.
func (tn *testNode) unprepare(t *testing.T, uid string) error {
	t.Helper()
	c := kubeletplugin.NamespacedObject{UID: types.UID(uid)}
	res, err := tn.UnprepareResourceClaims(context.Background(), []kubeletplugin.NamespacedObject{c})
	if err != nil {
		t.Fatal(err)
	}
	return res[c.UID]
}

// storedFiles returns how many grant files the record keeps in state.db.
func (tn *testNode) storedFiles(t *testing.T) uint64 {
	t.Helper()
	var g state.Gen
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { g, err = tx.Gen(testRecord); return err })
	if err != nil {
		t.Fatal(err)
	}
	return g.Counts.Files
}

// A Prepared block that was never authorized goes to Cleaning, and the
// claim's files go, on disk and stored (design L298, L300, L303).
func TestUnprepareReleasesPrepared(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	if n := tn.storedFiles(t); n != 2 {
		t.Fatalf("%d stored files after the grant, want 2", n)
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Cleaning" || b.ClaimUID != "" || b.PodUID != "" {
		t.Errorf("block %+v, want Cleaning with no holder", b)
	}
	if _, _, err := tn.grantFilesOnDisk(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("files on disk: %v", err)
	}
	if n := tn.storedFiles(t); n != 0 {
		t.Errorf("%d stored files, want 0", n)
	}
	if _, err := os.Lstat(filepath.Join(tn.Claims, testUID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config directory: %v", err)
	}
	if _, ok := tn.revocation(t, testUID); !ok {
		t.Error("no revocation")
	}
	if !strings.Contains(tn.log.String(), `"from":"Prepared","to":"Cleaning"`) {
		t.Errorf("events %q", tn.log.String())
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), ClaimRevoked) {
		t.Errorf("Prepare after Unprepare = %v, want %s", err, ClaimRevoked)
	}
	// kubelet may call again.
	if err := tn.unprepare(t, testUID); err != nil {
		t.Errorf("second Unprepare: %v", err)
	}
}

// Unprepare publishes the block Cleaning, also when the kubelet gives up
// then. The other block keeps its taint.
func TestUnpreparePublishesTaint(t *testing.T) {
	tn, _, other, taints := publishTwo(t)
	tn.mustPrepare(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	boottime := tn.Boottime
	tn.Boottime = func() int64 { cancel(); return boottime() }
	c := kubeletplugin.NamespacedObject{UID: testUID}
	if res, err := tn.UnprepareResourceClaims(ctx, []kubeletplugin.NamespacedObject{c}); err != nil || res[testUID] != nil {
		t.Fatalf("Unprepare = %v, %v", res[testUID], err)
	}
	if want := (taintsPlugin{testBlock: "Cleaning", other: "Cooling"}); !maps.Equal(taints, want) {
		t.Errorf("published taints %v, want %v", taints, want)
	}
}

// Unprepare publishes an Available block that the record does not list
// Frozen.
func TestUnpreparePublishesUnlistedFrozen(t *testing.T) {
	tn, _, other, taints := publishAvailable(t)
	tn.mustPrepare(t)
	tn.unlist(other)
	if err := errors.Join(tn.RetireBlocks(t.Context()), tn.unprepare(t, testUID)); err != nil {
		t.Fatal(err)
	}
	if want := (taintsPlugin{testBlock: "Cleaning", other: "Frozen"}); !maps.Equal(taints, want) {
		t.Errorf("published taints %v, want %v", taints, want)
	}
}

// An authorized relay that has not ended keeps its config directory and
// socket; its block moves on when the relay ends (design L301).
func TestUnprepareKeepsConfigWhileRelayAlive(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	epoch := ids.EpochID{3}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e := state.Epoch{Block: testBlock, ClaimUID: testUID, BootID: testUID}
		if err := tx.AddEpoch(testRecord, epoch, e); err != nil {
			return err
		}
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.Epoch = "Starting", epoch
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := tn.unprepare(t, testUID); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(tn.Claims, testUID, files.EndpointName)); err != nil {
			t.Errorf("config directory: %v", err)
		}
	}
	if _, err := os.Lstat(filepath.Join(tn.CDI, files.CDIFileName(testUID))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("CDI spec: %v", err)
	}
	if b := tn.block(t); b.State != "Starting" || b.ClaimUID != "" {
		t.Errorf("block %s held by %q, want Starting with no holder", b.State, b.ClaimUID)
	}
}

// A UID the node never granted only gets its revocation; one that is not
// a canonical UUID makes no path, and one state.db cannot key gets
// nothing (design L298).
func TestUnprepareUnknownUID(t *testing.T) {
	tn := newTestNode(t)
	other := filepath.Join(tn.Claims, "..", "keep")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		uid     string
		revoked bool
	}{
		{"0b5c2f9e-4d1a-4c3b-9e8f-7a6b5c4d3e2f", true},
		{"../keep", true},
		{"bad\x01uid", false},
	} {
		if err := tn.unprepare(t, c.uid); err != nil {
			t.Errorf("%q: %v", c.uid, err)
		}
		if !c.revoked {
			continue
		}
		if _, ok := tn.revocation(t, c.uid); !ok {
			t.Errorf("%q: not revoked", c.uid)
		}
	}
	if _, err := os.Lstat(other); err != nil {
		t.Errorf("a path outside the claims was touched: %v", err)
	}
	if b := tn.block(t); b.State != "Available" {
		t.Errorf("block %s", b.State)
	}
}

// otherUID is a claim other than testUID's.
const otherUID = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"

// A relay that Unprepare left running reaches the node on its socket
// again after the node restarts in the same boot, and its drain report
// is taken.
func TestRestartServesUnpreparedRelay(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	tn.stopServingAll()
	tn.relays = nil
	if err := errors.Join(tn.rebuild(t.Context()), tn.rewatch(t.Context())); err != nil {
		t.Fatal(err)
	}
	r, err := tn.send(testUID, authority.Request{V: 2, Op: authority.OpReportDraining, Epoch: epoch.String()})
	if b := tn.block(t); err != nil || r.Result != authority.OK || b.State != "Draining" || b.ClaimUID != "" {
		t.Errorf("ReportDraining after the restart: %+v, %v, block %s held by %q; want OK, Draining with no holder", r, err, b.State, b.ClaimUID)
	}
}

// Unprepare of another claim leaves this claim's open intent alone.
func TestUnprepareKeepsOtherClaimsIntent(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	if err := tn.unprepare(t, otherUID); err != nil {
		t.Fatal(err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if abandoned, err := tx.Abandoned(testRecord, in.TxnID); err != nil || abandoned {
			t.Errorf("Unprepare of %s: intent of %s abandoned %v, %v", otherUID, testUID, abandoned, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A relay alive for another claim on the block does not keep this claim's
// config directory.
func TestUnprepareOtherClaimsRelay(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	epoch := ids.EpochID{3}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if err := tx.AddEpoch(testRecord, epoch, state.Epoch{Block: testBlock, ClaimUID: otherUID, BootID: testUID}); err != nil {
			return err
		}
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.Epoch, b.ClaimUID = "Starting", epoch, otherUID
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if err := tn.configDir(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config directory of %s with only %s's relay alive: %v", testUID, otherUID, err)
	}
}

// The revocation abandons an open grant intent of the claim and deletes
// its stored files, in the same transaction (design L300).
func TestUnprepareAbandonsGrantIntent(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if abandoned, err := tx.Abandoned(testRecord, in.TxnID); err != nil || !abandoned {
			t.Errorf("intent abandoned %v, %v", abandoned, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := tn.storedFiles(t); n != 0 {
		t.Errorf("%d stored files, want 0", n)
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), ClaimRevoked) {
		t.Errorf("Prepare = %v, want %s", err, ClaimRevoked)
	}
}

// Each kubelet call and each socket request writes its events, with the
// outcome of each claim.
func TestRequestEvents(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.authorize(t)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if _, err := tn.prepare(t); err == nil {
		t.Fatal("Prepare after Unprepare: no error")
	}
	log := tn.log.String()
	for _, want := range []string{
		`"kind":"prepare","data":{"claims":["` + testUID + `"]}`,
		`"kind":"prepare-result","data":{"cdiID":"` + files.CDIID(testUID) + `","claim":"` + testUID + `"}`,
		`"kind":"authorize-result","data":{"claim":"` + testUID + `","detail":"gateIngress: no live socket alone","epoch":"","result":"Unavailable"}`,
		`"kind":"unprepare","data":{"claims":["` + testUID + `"]}`,
		`"kind":"unprepare-result","data":{"claim":"` + testUID + `"}`,
		`"kind":"prepare-result","data":{"claim":"` + testUID + `","error":"` + ClaimRevoked,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("events %q, want %s", log, want)
		}
	}
}

// The held-block report and Unprepare's look at the relay only read
// state.db, so bbolt's transaction ID stays.
func TestUnprepareReadsWriteNothing(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	kube := fake.NewClientset(testClaim(testUID))
	before := tn.txid(t)
	if _, _, err := tn.relayAlive(testUID); err != nil {
		t.Fatal(err)
	}
	if err := tn.reportPodsGone(t.Context(), kube); err != nil {
		t.Fatal(err)
	}
	if after := tn.txid(t); after != before {
		t.Errorf("txid %d after relayAlive and reportPodsGone, want %d", after, before)
	}
}

// A block whose claim is gone from the API stays held until kubelet calls
// Unprepare; past PodGoneTime of CLOCK_BOOTTIME it is reported, once. The
// claims are listed at most once per podsGoneEvery.
func TestReportPodsGone(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	logged := captureLog(t)
	c := testClaim(testUID)
	c.Name = "relay-1-endpoint"
	kube := fake.NewClientset(c)
	const every = podsGoneEvery
	for _, s := range []struct {
		after   time.Duration
		deleted bool
		want    int
		lists   int
	}{
		{0, false, 0, 1},
		{every - 1, false, 0, 1},
		{2 * PodGoneTime, false, 0, 2},
		{2*PodGoneTime + every, true, 0, 3},
		{3*PodGoneTime + every - 1, true, 0, 4},
		{3*PodGoneTime + 2*every - 1, true, 1, 5},
		{4*PodGoneTime + 2*every, true, 1, 6},
	} {
		if s.deleted && c != nil {
			if err := kube.ResourceV1().ResourceClaims(c.Namespace).Delete(t.Context(), c.Name, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			c = nil
		}
		tn.Boottime = func() int64 { return 42 + int64(s.after) }
		if err := tn.reportPodsGone(t.Context(), kube); err != nil {
			t.Fatal(err)
		}
		events, warnings := strings.Count(tn.log.String(), `"kind":"pod-gone"`), strings.Count(logged.String(), "level=WARN")
		if events != s.want || warnings != s.want {
			t.Errorf("after %v, claim deleted %v: %d events and %d warnings, want %d", s.after, s.deleted, events, warnings, s.want)
		}
		if got := lists(kube); got != s.lists {
			t.Errorf("after %v: %d lists of claims, want %d", s.after, got, s.lists)
		}
	}
	want := `"kind":"pod-gone","data":{"block":"` + testBlock + `","claim":"` + testUID + `","pod":"` + testPod + `"}`
	if !strings.Contains(tn.log.String(), want) {
		t.Errorf("events %q, want %s", tn.log.String(), want)
	}
}

// lists counts kube's lists of claims.
func lists(kube *fake.Clientset) int {
	n := 0
	for _, a := range kube.Actions() {
		if a.GetVerb() == "list" {
			n++
		}
	}
	return n
}

// A round whose list of claims fails waits podsGoneEvery for the next
// list, as one that succeeds does.
func TestReportPodsGoneListFails(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	kube := fake.NewClientset(testClaim(testUID))
	kube.PrependReactor("list", "resourceclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("no API server")
	})
	for _, s := range []struct {
		after  time.Duration
		lists  int
		failed bool
	}{
		{0, 1, true},
		{podsGoneEvery - 1, 1, false},
		{podsGoneEvery, 2, true},
	} {
		tn.Boottime = func() int64 { return 42 + int64(s.after) }
		err := tn.reportPodsGone(t.Context(), kube)
		if got := lists(kube); got != s.lists || (err != nil) != s.failed {
			t.Errorf("after %v: %d lists of claims, error %v; want %d lists, an error %v", s.after, got, err, s.lists, s.failed)
		}
	}
}

// The list of claims lasts TAPI, not longer, while the API server does not
// answer it.
func TestReportPodsGoneUnanswered(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.mustPrepare(t)
	client, err := kubernetes.NewForConfig(unanswered(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	lastsTAPI(t, func(ctx context.Context) { _ = tn.reportPodsGone(ctx, client) })
}

// Only a core Pod of the block's Pod UID in its claim's reservedFor keeps
// a held block from being reported.
func TestReportPodsGoneConsumers(t *testing.T) {
	const other = "0b1c2d3e-4f5a-4b6c-8d7e-9f0a1b2c3d4e"
	for _, c := range []struct {
		name     string
		reserved []resourceapi.ResourceClaimConsumerReference
		want     int
	}{
		{"its Pod and another consumer", []resourceapi.ResourceClaimConsumerReference{
			{Resource: "pods", Name: "relay-1", UID: testPod}, {APIGroup: "example.com", Resource: "widgets", Name: "w", UID: other}}, 0},
		{"another Pod", []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: "relay-2", UID: other}}, 1},
		{"pods of another group", []resourceapi.ResourceClaimConsumerReference{
			{APIGroup: "example.com", Resource: "pods", Name: "relay-1", UID: testPod}}, 1},
		{"another core resource", []resourceapi.ResourceClaimConsumerReference{{Resource: "widgets", Name: "relay-1", UID: testPod}}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newTestNode(t)
			tn.mustPrepare(t)
			claim := testClaim(testUID)
			claim.Name = "relay-1-endpoint"
			claim.Status.ReservedFor = c.reserved
			kube := fake.NewClientset(claim)
			for _, after := range []time.Duration{0, PodGoneTime} {
				tn.Boottime = func() int64 { return 42 + int64(after) }
				if err := tn.reportPodsGone(t.Context(), kube); err != nil {
					t.Fatal(err)
				}
			}
			if got := strings.Count(tn.log.String(), `"kind":"pod-gone"`); got != c.want {
				t.Errorf("%d pod-gone events, want %d", got, c.want)
			}
		})
	}
}

// A release for a claim that no longer holds the block keeps the hold of
// the claim that does.
func TestReleaseKeepsOtherHolder(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	if err := tn.Node.release(t.Context(), otherUID, testBlock, state.SourceUnprepare); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Prepared" || b.ClaimUID != testUID {
		t.Errorf("block %s held by %q, want Prepared held by %s", b.State, b.ClaimUID, testUID)
	}
}
