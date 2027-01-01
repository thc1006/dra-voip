//go:build linux && dravoip_baseline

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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// phase returns p in phase ph.
func phase(p *corev1.Pod, ph corev1.PodPhase) *corev1.Pod {
	p = p.DeepCopy()
	p.Status.Phase = ph
	return p
}

// A grant ends with its Pod, and only then: a Pod that the informers lack
// but the API server has keeps its block, and so does every Pod while the
// API server cannot be read.
func TestBaselineRelease(t *testing.T) {
	refuse := func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("connection refused")
	}
	for _, tc := range []struct {
		name string
		seen func(p *corev1.Pod) []*corev1.Pod // by the informers
		live func(p *corev1.Pod) *corev1.Pod   // on the API server, nil for none
		down bool
		want string
	}{
		{"runs", func(p *corev1.Pod) []*corev1.Pod { return []*corev1.Pod{p} }, func(p *corev1.Pod) *corev1.Pod { return p }, false, "Prepared"},
		{"not seen yet", func(*corev1.Pod) []*corev1.Pod { return nil }, func(p *corev1.Pod) *corev1.Pod { return p }, false, "Prepared"},
		{"gone", func(*corev1.Pod) []*corev1.Pod { return nil }, func(*corev1.Pod) *corev1.Pod { return nil }, false, "Cleaning"},
		{"gone, another took its name", func(*corev1.Pod) []*corev1.Pod { return nil }, func(p *corev1.Pod) *corev1.Pod {
			p = p.DeepCopy()
			p.UID = otherUID
			return p
		}, false, "Cleaning"},
		{"failed", func(p *corev1.Pod) []*corev1.Pod { return []*corev1.Pod{phase(p, corev1.PodFailed)} },
			func(p *corev1.Pod) *corev1.Pod { return phase(p, corev1.PodFailed) }, false, "Cleaning"},
		{"succeeded", func(p *corev1.Pod) []*corev1.Pod { return []*corev1.Pod{phase(p, corev1.PodSucceeded)} },
			func(p *corev1.Pod) *corev1.Pod { return phase(p, corev1.PodSucceeded) }, false, "Cleaning"},
		{"unknown", func(p *corev1.Pod) []*corev1.Pod { return []*corev1.Pod{phase(p, "Unknown")} },
			func(p *corev1.Pod) *corev1.Pod { return phase(p, "Unknown") }, false, "Prepared"},
		{"gone, the API server down", func(*corev1.Pod) []*corev1.Pod { return nil }, func(*corev1.Pod) *corev1.Pod { return nil }, true, "Prepared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tn, block := baselineNode(t)
			p := gatedPod(block)
			if err := tn.preparePod(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			p.Spec.SchedulingGates = nil
			kube := fake.NewClientset()
			if l := tc.live(p); l != nil {
				kube = fake.NewClientset(l)
			}
			if tc.down {
				kube.PrependReactor("list", "pods", refuse)
			}
			if err := tn.syncPods(t.Context(), kube, tc.seen(p)); (err != nil) != tc.down {
				t.Errorf("syncPods = %v", err)
			}
			b, _ := tn.stored(t, block)
			if held := b.ClaimUID == testUID; b.State != tc.want || held != (tc.want == "Prepared") {
				t.Errorf("block %s, held %v, want %s", b.State, held, tc.want)
			}
		})
	}
}

// A Pod that the informers lack keeps its block wherever it is in the API
// server's lists.
func TestBaselineKeepsPodBehindAnother(t *testing.T) {
	tn, block := baselineNode(t)
	p := gatedPod(block)
	if err := tn.preparePod(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	p.Spec.SchedulingGates = nil
	tn.Namespaces = []string{"other", p.Namespace}
	first := p.DeepCopy()
	first.Name, first.UID = "a-"+p.Name, otherUID
	if err := tn.syncPods(t.Context(), fake.NewClientset(first, p), nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := tn.stored(t, block); b.State != "Prepared" || b.ClaimUID != testUID {
		t.Errorf("block %s of %q, want Prepared of %s", b.State, b.ClaimUID, testUID)
	}
}

// A Pod that went while its grant was open gets no block later.
func TestBaselineReleaseOpenGrant(t *testing.T) {
	tn, block := baselineNode(t)
	in := reconcile.Intent{TxnID: [16]byte{7}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: block, ToState: "Prepared", ClaimUID: testUID, PodUID: testPod}}
	if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(in) }); err != nil {
		t.Fatal(err)
	}
	if err := tn.syncPods(t.Context(), fake.NewClientset(), nil); err != nil {
		t.Fatal(err)
	}
	if holders, err := tn.holders(); err != nil || len(holders) > 0 {
		t.Errorf("holders %v, %v, want none", holders, err)
	}
	if err := state.View(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if _, ok, err := tx.Claim(state.Revoked, testUID); err != nil || !ok {
			t.Errorf("grant revoked: %v, %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// watchGrants admits a Pod once it is made and releases its block once it
// is deleted, and leaves the Pods of other nodes alone.
func TestBaselineWatchGrants(t *testing.T) {
	tn, block := baselineNode(t)
	other := gatedPod(block)
	other.Name, other.UID, other.Labels[endpoint.NodeLabel] = "relay-2", otherUID, "worker-b"
	kube := fake.NewClientset(other)
	ctx, cancel := context.WithCancel(t.Context())
	wait, err := tn.watchGrants(ctx, kube)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); wait() }()
	until := func(what string, f func() bool) {
		t.Helper()
		for deadline := time.Now().Add(publishWait); !f(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("not %s after %v", what, publishWait)
			}
		}
	}
	p := gatedPod(block)
	if _, err := kube.CoreV1().Pods(p.Namespace).Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	until("admitted", func() bool { return gates(t, kube, p) == 0 })
	if err := kube.CoreV1().Pods(p.Namespace).Delete(t.Context(), p.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	until("released", func() bool { b, _ := tn.stored(t, block); return b.State == "Cleaning" })
	if n := gates(t, kube, other); n != 1 {
		t.Errorf("the other node's Pod has %d gates, want 1", n)
	}
}
