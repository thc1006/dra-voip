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

package controller

import (
	"context"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"

	"github.com/thc1006/dra-voip/internal/metrics"
)

// allocationToReady returns the sample count and sum of
// metrics.AllocationToReadySeconds.
func allocationToReady(t *testing.T) (uint64, float64) {
	t.Helper()
	var m dto.Metric
	if err := metrics.AllocationToReadySeconds.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram().GetSampleCount(), m.GetHistogram().GetSampleSum()
}

// relayPod is voip-ns1's relay Pod name, scheduled at scheduled, and
// Ready since ready unless ready is zero.
func relayPod(name string, scheduled, ready time.Time) *corev1.Pod {
	status := corev1.ConditionTrue
	if ready.IsZero() {
		status = corev1.ConditionFalse
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "voip-ns1", UID: types.UID("uid-" + name),
			Annotations: map[string]string{admittedByAnnotation: "ledger-1/101"}},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(scheduled)},
			{Type: corev1.PodReady, Status: status, LastTransitionTime: metav1.NewTime(ready)},
		}},
	}
}

// The Pods watch observes the time from PodScheduled to Ready once for
// each relay Pod, when it first turns Ready, and never for another Pod or
// for one bound to a node before the watch began. It needs no witness source.
func TestAllocationToReady(t *testing.T) {
	at := time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC)
	caller := relayPod("caller", at, time.Time{})
	caller.Annotations = nil
	bound := relayPod("relay-3", at, time.Time{})
	bound.Spec.NodeName = "worker-a"
	c := fake.NewClientset(ledger(nil), relayPod("relay-1", at, time.Time{}), relayPod("relay-2", at, time.Time{}), bound, caller)
	r := NewRelays(c, &fakeRelays{}, images, new(events).warn, quiet)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	wait, err := r.Start(ctx, []string{"voip-ns1"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); wait() }()
	if !cache.WaitForCacheSync(ctx.Done(), r.Synced) {
		t.Fatal("not synced within 10 s")
	}
	n0, sum0 := allocationToReady(t)
	caller.Status.Conditions[1] = corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at.Add(30 * time.Second))}
	back := relayPod("relay-3", at, at.Add(time.Hour))
	back.Spec.NodeName = "worker-a"
	// relay-1 first changes its Ready condition without turning Ready.
	notReady := relayPod("relay-1", at, at.Add(2*time.Second))
	notReady.Status.Conditions[1].Status = corev1.ConditionFalse
	// relay-2 turns Ready last, so its observation follows the others.
	for _, p := range []*corev1.Pod{notReady, relayPod("relay-1", at, at.Add(7*time.Second)), relayPod("relay-1", at, time.Time{}),
		relayPod("relay-1", at, at.Add(60*time.Second)), caller, back, relayPod("relay-2", at, at.Add(3*time.Second))} {
		if _, err := c.CoreV1().Pods("voip-ns1").UpdateStatus(ctx, p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for {
		n, sum := allocationToReady(t)
		if n-n0 >= 2 {
			if n-n0 != 2 || sum-sum0 != 10 {
				t.Errorf("%d observations of %v s in all, want 2 of 10 s", n-n0, sum-sum0)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("%d observations in 10 s, want 2", n-n0)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// A deleted Pod is forgotten.
	if err := c.CoreV1().Pods("voip-ns1").Delete(ctx, "relay-1", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	known := func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.ready["uid-relay-1"]
	}
	for known() {
		if ctx.Err() != nil {
			t.Fatal("relay-1 still known 10 s after the start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
