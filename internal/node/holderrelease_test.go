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
	"encoding/json"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeHolderReleases holds HolderReleases by name.
type fakeHolderReleases struct {
	objs      map[string]*v1alpha1.HolderRelease
	statusErr error

	// mu guards objs against a running node's round.
	mu sync.Mutex
}

func (f *fakeHolderReleases) List(context.Context, metav1.ListOptions) (*v1alpha1.HolderReleaseList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := &v1alpha1.HolderReleaseList{}
	for _, hr := range f.objs {
		l.Items = append(l.Items, *hr.DeepCopy())
	}
	return l, nil
}

func (f *fakeHolderReleases) UpdateStatus(_ context.Context, hr *v1alpha1.HolderRelease) (*v1alpha1.HolderRelease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	f.objs[hr.Name].Status = hr.Status
	return hr, nil
}

// ask adds a HolderRelease of testBlock and uid for node, and returns its
// name.
func (f *fakeHolderReleases) ask(node, uid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.objs == nil {
		f.objs = map[string]*v1alpha1.HolderRelease{}
	}
	name := v1alpha1.HolderReleaseName(node, testBlock, uid)
	f.objs[name] = &v1alpha1.HolderRelease{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.HolderReleaseSpec{Node: node, Block: testBlock, ClaimUID: uid}}
	return name
}

func (f *fakeHolderReleases) status(name string) v1alpha1.HolderReleaseStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.objs[name].Status
}

// writeCheckpoint writes a kubelet DRA checkpoint that lists uids.
func (tn *testNode) writeCheckpoint(t *testing.T, uids ...string) {
	t.Helper()
	var claims []map[string]string
	for _, uid := range uids {
		claims = append(claims, map[string]string{"ClaimUID": uid})
	}
	data, err := json.Marshal(map[string]any{"kind": "DRACheckpoint", "apiVersion": "checkpoint.dra.kubelet.k8s.io/v1", "ClaimInfoStateList": claims})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"Data": string(data), "Checksum": crc32.ChecksumIEEE(data)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tn.KubeletCheckpoint, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// revocation returns uid's revocation, if any.
func (tn *testNode) revocation(t *testing.T, uid string) (state.ClaimEntry, bool) {
	t.Helper()
	var e state.ClaimEntry
	var ok bool
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { e, ok, err = tx.Claim(state.Revoked, uid); return err })
	if err != nil {
		t.Fatal(err)
	}
	return e, ok
}

// A holder in Prepared, Cleaning or Cooling is revoked and cleared as
// Unprepare does; Prepared moves to Cleaning (design L796).
func TestClearHolder(t *testing.T) {
	for _, c := range []struct{ from, to string }{{"Prepared", "Cleaning"}, {"Cleaning", "Cleaning"}, {"Cooling", "Cooling"}} {
		tn := newTestNode(t)
		tn.prepared(t)
		tn.setBlock(t, c.from, false)
		if refusal, err := tn.clearHolder(t.Context(), testBlock, testUID); refusal != "" || err != nil {
			t.Fatalf("%s: clearHolder = %q, %v", c.from, refusal, err)
		}
		if b := tn.block(t); b.State != c.to || b.ClaimUID != "" || b.PodUID != "" {
			t.Errorf("%s: block %+v, want %s with no holder", c.from, b, c.to)
		}
		if e, ok := tn.revocation(t, testUID); !ok || e.Source != state.SourceClearHolder || e.Block != testBlock {
			t.Errorf("%s: revocation %+v, %t; want one of %s by %s", c.from, e, ok, testBlock, state.SourceClearHolder)
		}
		if _, _, err := tn.grantFilesOnDisk(); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: files on disk: %v", c.from, err)
		}
		if _, err := os.Lstat(filepath.Join(tn.Claims, testUID)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: config directory: %v", c.from, err)
		}
		if n := tn.storedFiles(t); n != 0 {
			t.Errorf("%s: %d stored files, want 0", c.from, n)
		}
	}
}

// A block whose relay may still run, or that is not held by the claim,
// keeps its holder and the claim is not revoked.
func TestClearHolderRefused(t *testing.T) {
	for _, c := range []struct{ state, block, uid, want string }{
		{"Starting", testBlock, testUID, "block " + testBlock + " is Starting, not Prepared, Cleaning or Cooling"},
		{"Serving", testBlock, testUID, "is Serving"},
		{"Draining", testBlock, testUID, "is Draining"},
		{"Quarantined", testBlock, testUID, "is Quarantined"},
		{"Retired", testBlock, testUID, "is Retired"},
		{"Prepared", testBlock, otherUID, "claim " + otherUID + " does not hold block " + testBlock},
		{"Prepared", "ep-000000000000000000000000", testUID, "block ep-000000000000000000000000 is not on this node"},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State = c.state
				if c.state == "Retired" {
					b.RetiredFrom = "Quarantined"
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		refusal, err := tn.clearHolder(t.Context(), c.block, c.uid)
		if err != nil || !strings.Contains(refusal, c.want) {
			t.Errorf("%s %s of %s: clearHolder = %q, %v; want a refusal with %q", c.state, c.uid, c.block, refusal, err, c.want)
		}
		if b := tn.block(t); b.State != c.state || b.ClaimUID != testUID {
			t.Errorf("%s %s of %s: block %+v, want %s held by %s", c.state, c.uid, c.block, b, c.state, testUID)
		}
		if _, ok := tn.revocation(t, c.uid); ok {
			t.Errorf("%s %s of %s: revoked", c.state, c.uid, c.block)
		}
		if _, _, err := tn.grantFilesOnDisk(); err != nil {
			t.Errorf("%s %s of %s: files on disk: %v", c.state, c.uid, c.block, err)
		}
	}
}

// A HolderRelease of a held block whose claim is gone from the API and
// from the kubelet's checkpoint, with no socket on the block's ports,
// clears the holder and gets Cleared (design L790 to L796).
func TestAnswerHolderReleaseClears(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	tn.writeCheckpoint(t, otherUID)
	name := tn.hrs.ask("worker-a", testUID)
	other := tn.hrs.ask("worker-b", testUID)
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	if got := tn.hrs.status(name); got != (v1alpha1.HolderReleaseStatus{Result: "Cleared"}) {
		t.Errorf("status %+v, want Cleared", got)
	}
	if b := tn.block(t); b.State != "Cleaning" || b.ClaimUID != "" {
		t.Errorf("block %+v, want Cleaning with no holder", b)
	}
	if r := tn.reason(t); r != state.SourceClearHolder {
		t.Errorf("moved to Cleaning for %q, want %q", r, state.SourceClearHolder)
	}
	if e, ok := tn.revocation(t, testUID); !ok || e.Source != state.SourceClearHolder {
		t.Errorf("revocation %+v, %t; want one by %s", e, ok, state.SourceClearHolder)
	}
	if got := tn.hrs.status(other); got != (v1alpha1.HolderReleaseStatus{}) {
		t.Errorf("another node's HolderRelease got %+v", got)
	}
}

// A failed check refuses the HolderRelease with the reason and keeps the
// holder.
func TestAnswerHolderReleaseRefused(t *testing.T) {
	for _, c := range []struct {
		name, uid, want string
		claimIn         string   // the claim's namespace, "" without one
		listed          []string // by the kubelet's checkpoint, none without one
		dump            sockdiag.Dump
		state           string
	}{
		{name: "claim in the API", uid: testUID, claimIn: "voip-demo", listed: []string{}, want: "the claim is still in the API"},
		{name: "claim in a namespace not managed", uid: testUID, claimIn: "voip-other", listed: []string{}, want: "the claim is still in the API"},
		{name: "claim in the checkpoint", uid: testUID, listed: []string{testUID}, want: "the kubelet's checkpoint lists the claim"},
		{name: "no checkpoint", uid: testUID, want: "dra_manager_state: no such file or directory"},
		{name: "socket", uid: testUID, listed: []string{}, dump: gateDump("10.77.0.11:25001", 77), want: "socket 10.77.0.11:25001 is bound"},
		{name: "Serving", uid: testUID, listed: []string{}, state: "Serving", want: "is Serving, not Prepared, Cleaning or Cooling"},
		{name: "other holder", uid: otherUID, listed: []string{}, want: "does not hold block"},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		kube := fake.NewClientset()
		if c.claimIn != "" {
			claim := testClaim(testUID)
			claim.Namespace = c.claimIn
			kube = fake.NewClientset(claim)
		}
		if c.listed != nil {
			tn.writeCheckpoint(t, c.listed...)
		}
		if c.dump.Complete {
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: c.dump}
		}
		if c.state != "" {
			tn.setBlock(t, c.state, false)
		}
		name := tn.hrs.ask("worker-a", c.uid)
		if err := tn.AnswerHolderReleases(t.Context(), kube); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := tn.hrs.status(name); got.Result != "Refused" || !strings.Contains(got.Reason, c.want) {
			t.Errorf("%s: status %+v, want Refused with %q", c.name, got, c.want)
		}
		if b := tn.block(t); b.ClaimUID != testUID {
			t.Errorf("%s: block %+v, want it held by %s", c.name, b, testUID)
		}
	}
}

// A node that may not list the claims of every namespace refuses, and keeps
// the holder.
func TestAnswerHolderReleaseForbidden(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	tn.writeCheckpoint(t)
	kube := fake.NewClientset()
	kube.PrependReactor("list", "resourceclaims", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() != metav1.NamespaceAll {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(resourceapi.Resource("resourceclaims"), "", nil)
	})
	name := tn.hrs.ask("worker-a", testUID)
	if err := tn.AnswerHolderReleases(t.Context(), kube); err != nil {
		t.Fatal(err)
	}
	if got := tn.hrs.status(name); got.Result != "Refused" || !strings.Contains(got.Reason, "may not list the claims") {
		t.Errorf("status %+v, want Refused", got)
	}
	if b := tn.block(t); b.ClaimUID != testUID {
		t.Errorf("block %+v, want it held by %s", b, testUID)
	}
}

// The claims are read in pages: a claim on a later page refuses, and a page
// that fails leaves the HolderRelease for the next round.
func TestAnswerHolderReleasePages(t *testing.T) {
	for _, c := range []struct {
		name, last, result string
		failed             bool
	}{
		{name: "claim on the last page", last: testUID, result: "Refused"},
		{name: "claim on no page", last: otherUID, result: "Cleared"},
		{name: "last page not read", failed: true},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		tn.writeCheckpoint(t)
		kube := fake.NewClientset()
		kube.PrependReactor("list", "resourceclaims", func(a k8stesting.Action) (bool, runtime.Object, error) {
			opts := a.(k8stesting.ListActionImpl).ListOptions
			if opts.Limit <= 0 {
				t.Errorf("%s: a list without a limit", c.name)
			}
			switch {
			case opts.Continue == "":
				return true, &resourceapi.ResourceClaimList{ListMeta: metav1.ListMeta{Continue: "next"}, Items: []resourceapi.ResourceClaim{*testClaim(otherUID)}}, nil
			case c.failed:
				return true, nil, apierrors.NewResourceExpired("the continue token has expired")
			}
			return true, &resourceapi.ResourceClaimList{Items: []resourceapi.ResourceClaim{*testClaim(c.last)}}, nil
		})
		name := tn.hrs.ask("worker-a", testUID)
		if err := tn.AnswerHolderReleases(t.Context(), kube); (err != nil) != c.failed {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := tn.hrs.status(name); got.Result != c.result {
			t.Errorf("%s: status %+v, want %q", c.name, got, c.result)
		}
		if b := tn.block(t); (b.ClaimUID == "") != (c.result == "Cleared") {
			t.Errorf("%s: block %+v", c.name, b)
		}
	}
}

// A HolderRelease with a result is not checked again, even once its
// checks would pass.
func TestAnswerHolderReleaseAnswered(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	tn.writeCheckpoint(t)
	name := tn.hrs.ask("worker-a", testUID)
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset(testClaim(testUID))); err != nil {
		t.Fatal(err)
	}
	want := tn.hrs.status(name)
	if want.Result != "Refused" {
		t.Fatalf("status %+v, want Refused", want)
	}
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	if got := tn.hrs.status(name); got != want {
		t.Errorf("status after the claim is gone %+v, want %+v", got, want)
	}
	if b := tn.block(t); b.ClaimUID != testUID {
		t.Errorf("block %+v, want it held by %s", b, testUID)
	}
}

// A check that may pass later leaves the HolderRelease without a result
// and the holder in place, until a later round answers it.
func TestAnswerHolderReleaseRetries(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	tn.writeCheckpoint(t)
	name := tn.hrs.ask("worker-a", testUID)
	down := fake.NewClientset()
	down.PrependReactor("list", "resourceclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("API server down")
	})
	up := fake.NewClientset()
	for _, s := range []struct {
		name string
		kube *fake.Clientset
		dump sockdiag.Dump
	}{
		{"claims not listed", down, sockdiag.Dump{Complete: true}},
		{"scan incomplete", up, sockdiag.Dump{}},
	} {
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: s.dump}
		if err := tn.AnswerHolderReleases(t.Context(), s.kube); err == nil {
			t.Errorf("%s: no error", s.name)
		}
		if got := tn.hrs.status(name); got != (v1alpha1.HolderReleaseStatus{}) {
			t.Errorf("%s: status %+v, want none", s.name, got)
		}
		if b := tn.block(t); b.ClaimUID != testUID {
			t.Errorf("%s: block %+v, want it held by %s", s.name, b, testUID)
		}
	}
	tn.dumps = nil
	if err := tn.AnswerHolderReleases(t.Context(), up); err != nil {
		t.Fatal(err)
	}
	if got := tn.hrs.status(name); got != (v1alpha1.HolderReleaseStatus{Result: "Cleared"}) {
		t.Errorf("status %+v, want Cleared", got)
	}
}

// The list of claims and the status write for a HolderRelease each last
// TAPI, not longer, while the API server does not answer them.
func TestAnswerHolderReleaseUnanswered(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.hrs.ask("worker-a", testUID)
	refused := v1alpha1.HolderRelease{ObjectMeta: metav1.ObjectMeta{Name: "hr-1"}, Spec: v1alpha1.HolderReleaseSpec{Node: "worker-a", Block: "ep-none", ClaimUID: testUID}}
	cfg := unanswered(t, map[string]runtime.Object{"GET": &v1alpha1.HolderReleaseList{Items: []v1alpha1.HolderRelease{refused}}})
	releases, err := kube.NewHolderReleases(cfg)
	client, err1 := kubernetes.NewForConfig(unanswered(t, nil))
	if err := errors.Join(err, err1); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		releases HolderReleases
	}{{"claim list", &tn.hrs}, {"status write", releases}} {
		t.Run(c.name, func(t *testing.T) {
			tn.HolderReleases = c.releases
			lastsTAPI(t, func(ctx context.Context) { _ = tn.AnswerHolderReleases(ctx, client) })
		})
	}
}

// A holder cleared in a round whose status write failed is answered, and
// logged, Cleared later. One that Unprepare released is refused: the
// HolderRelease cleared nothing.
func TestAnswerHolderReleaseClearedBefore(t *testing.T) {
	logged := captureLog(t)
	tn := newTestNode(t)
	tn.prepared(t)
	tn.writeCheckpoint(t)
	name := tn.hrs.ask("worker-a", testUID)
	tn.hrs.statusErr = errors.New("conflict")
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err == nil {
		t.Error("no error from the failed status write")
	}
	if b := tn.block(t); b.ClaimUID != "" {
		t.Fatalf("block %+v, want no holder", b)
	}
	if strings.Contains(logged.String(), "answered HolderRelease") {
		t.Errorf("answer logged before its status was written:\n%s", logged.String())
	}
	tn.hrs.statusErr = nil
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	if got := tn.hrs.status(name); got != (v1alpha1.HolderReleaseStatus{Result: "Cleared"}) {
		t.Errorf("status %+v, want Cleared", got)
	}
	if !strings.Contains(logged.String(), "msg=\"answered HolderRelease\" holderRelease="+name+" result=Cleared") {
		t.Errorf("Cleared answer not logged:\n%s", logged.String())
	}
	const elsewhere = "ep-000000000000000000000000"
	name = v1alpha1.HolderReleaseName("worker-a", elsewhere, testUID)
	tn.hrs.mu.Lock()
	tn.hrs.objs[name] = &v1alpha1.HolderRelease{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.HolderReleaseSpec{Node: "worker-a", Block: elsewhere, ClaimUID: testUID}}
	tn.hrs.mu.Unlock()
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	if got, want := tn.hrs.status(name), "is not on this node"; got.Result != "Refused" || !strings.Contains(got.Reason, want) {
		t.Errorf("another block: status %+v, want Refused with %q", got, want)
	}

	tn = newTestNode(t)
	tn.prepared(t)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	name = tn.hrs.ask("worker-a", testUID)
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	if got, want := tn.hrs.status(name), "does not hold block"; got.Result != "Refused" || !strings.Contains(got.Reason, want) {
		t.Errorf("after Unprepare: status %+v, want Refused with %q", got, want)
	}

	// A clear that stopped after the revocation left the holder.
	tn = newTestNode(t)
	tn.prepared(t)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e := state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourceClearHolder}
		if _, err := tx.AddClaim(state.Revoked, testUID, e); err != nil {
			return err
		}
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.State = "Quarantined"; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	name = tn.hrs.ask("worker-a", testUID)
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	if got, want := tn.hrs.status(name), "is Quarantined"; got.Result != "Refused" || !strings.Contains(got.Reason, want) {
		t.Errorf("revoked, still holding: status %+v, want Refused with %q", got, want)
	}
}

// A claim whose grant has no known outcome and that kubelet neither
// prepares nor unprepares again is cleared as a holder is: the grant is
// abandoned, whether or not its CAS took effect, and another block can be
// granted. A status write that failed is answered Cleared later.
func TestAnswerHolderReleaseOpenGrant(t *testing.T) {
	for _, took := range []bool{false, true} {
		tn, other := startTwo(t)
		if took {
			tn.api.lostCAS = 1
		} else {
			tn.api.casErrs = 1
		}
		if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("took %t: Prepare: %v, want an unknown outcome", took, err)
		}
		tn.writeCheckpoint(t)
		name := tn.hrs.ask("worker-a", testUID)
		tn.hrs.statusErr = errors.New("conflict")
		if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err == nil {
			t.Errorf("took %t: no error from the failed status write", took)
		}
		tn.hrs.statusErr = nil
		if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
			t.Fatal(err)
		}
		if got := tn.hrs.status(name); got != (v1alpha1.HolderReleaseStatus{Result: "Cleared"}) {
			t.Errorf("took %t: status %+v, want Cleared", took, got)
		}
		if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
			t.Errorf("took %t: SyncTightenings: %v", took, err)
		}
		c := testClaim(otherUID)
		c.Status.Allocation.Devices.Results[0].Device = other
		res, err := tn.PrepareResourceClaims(t.Context(), []*resourceapi.ResourceClaim{c})
		if err := errors.Join(err, res[c.UID].Err); err != nil {
			t.Errorf("took %t: Prepare of another claim on the other block: %v", took, err)
		}
		if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" {
			t.Errorf("took %t: block %+v, want Available with no holder", took, b)
		}
	}
}

// A claim with an open grant is refused for another block, and so is one
// whose grant a quarantine of the block abandoned.
func TestAnswerHolderReleaseOpenGrantRefused(t *testing.T) {
	for _, abandoned := range []bool{false, true} {
		tn, other := startTwo(t)
		tn.api.casErrs = 1
		if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("Prepare: %v, want an unknown outcome", err)
		}
		tn.writeCheckpoint(t)
		name, open := tn.hrs.ask("worker-a", testUID), 0
		if abandoned {
			if err := tn.quarantine(t.Context(), testBlock, "Available", "CoolingInbound"); err != nil {
				t.Fatal(err)
			}
		} else {
			tn.hrs.objs[name].Spec.Block, open = other, 1
		}
		if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil {
			t.Fatal(err)
		}
		if got, want := tn.hrs.status(name), "does not hold block"; got.Result != "Refused" || !strings.Contains(got.Reason, want) {
			t.Errorf("abandoned %t: status %+v, want Refused with %q", abandoned, got, want)
		}
		if _, revoked := tn.revocation(t, testUID); revoked || len(tn.openIntents(t)) != open {
			t.Errorf("abandoned %t: revoked %t, open intents %+v; want no revocation and %d open", abandoned, revoked, tn.openIntents(t), open)
		}
	}
}

// A running node answers the HolderReleases of its node in its rounds.
func TestRunAnswersHolderRelease(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	tn.writeCheckpoint(t)
	name := tn.hrs.ask("worker-a", testUID)
	for deadline := time.Now().Add(10 * time.Second); tn.hrs.status(name).Result == ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("HolderRelease %s not answered", name)
		}
	}
	if got := tn.hrs.status(name); got.Result != "Cleared" {
		t.Errorf("status %+v, want Cleared", got)
	}
}
