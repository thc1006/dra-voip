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
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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

// The time from PodScheduled to Ready is observed once, when the set
// becomes a candidate; not at its registration, nor once it is one.
func TestAllocationToReady(t *testing.T) {
	scheduled := time.Date(2026, 12, 14, 19, 0, 0, 0, time.UTC)
	pod := readyPod()
	pod.Status.Conditions = []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(scheduled)},
		{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(scheduled.Add(7 * time.Second))},
	}
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
	kc := fake.NewClientset(pod, workerA(corev1.ConditionTrue))
	r := &Registrar{Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}, Sets: sets,
		Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
	n0, sum0 := allocationToReady(t)
	for i, want := range []uint64{0, 1, 1} {
		r.sync(t.Context(), 5)
		if n, sum := allocationToReady(t); n-n0 != want || n-n0 == 1 && sum-sum0 != 7 {
			t.Errorf("pass %d: %d observations of %v s in all, want %d of 7 s", i+1, n-n0, sum-sum0, want)
		}
	}
	if len(sets.writes) != 2 || !sets.writes[1].Candidate {
		t.Errorf("writes %+v, want the registration and then a candidate", sets.writes)
	}
}
