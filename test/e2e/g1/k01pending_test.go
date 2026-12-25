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

package g1

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// The message of X2, kind v1.37.3 with the example driver.
const x2 = "0/3 nodes are available: 1 node(s) had untolerated taint(s), 2 cannot allocate all claims. preemption: 0/3 nodes are available: 3 Preemption is not helpful for scheduling."

func pending(msg string) corev1.Pod {
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-3"}, Status: corev1.PodStatus{Phase: corev1.PodPending}}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Reason: corev1.PodReasonUnschedulable, Message: msg}}
	return p
}

// running returns a relay on device of pool, its claim reserved for its Pod.
func running(name, pool, device string) Relay {
	uid := types.UID(name + "-uid")
	r := Relay{Pod: corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid}}}
	r.Claim.Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: name, UID: uid}}
	r.Claim.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
		Results: []resourceapi.DeviceRequestAllocationResult{{Driver: "dra.voip", Pool: pool, Device: device}}}}
	return r
}

func waiter(pods []corev1.Pod, claims []resourceapi.ResourceClaim, podsWhole, claimsWhole bool) Waiter {
	return Waiter{Pods: pods, Claims: claims, PodsWhole: podsWhole, ClaimsWhole: claimsWhole}
}

func TestPendingReason(t *testing.T) {
	scheduled := pending(x2)
	scheduled.Spec.NodeName = "worker"
	allocated := resourceapi.ResourceClaim{Status: resourceapi.ResourceClaimStatus{Allocation: &resourceapi.AllocationResult{}}}
	other := running("relay-2", "pool-b", "b0")
	other.Claim.Status.ReservedFor[0].UID = "another-pod"
	for _, tc := range []struct {
		name    string
		w       Waiter
		running []Relay
		want    runjson.JudgmentResult
	}{
		{"pending for DRA", waiter([]corev1.Pod{pending(""), pending(x2)}, make([]resourceapi.ResourceClaim, 2), true, true),
			[]Relay{running("relay-1", "pool-a", "a0"), running("relay-2", "pool-b", "b0")}, "holds"},
		{"watch broke", waiter([]corev1.Pod{pending(x2)}, make([]resourceapi.ResourceClaim, 1), false, true), nil, "void"},
		{"claim watch broke", waiter([]corev1.Pod{pending(x2)}, make([]resourceapi.ResourceClaim, 1), true, false), nil, "void"},
		{"watch broke before the scheduler", waiter([]corev1.Pod{pending("")}, make([]resourceapi.ResourceClaim, 1), false, true), nil, "void"},
		{"scheduled before the watch broke", waiter([]corev1.Pod{pending(x2), scheduled}, make([]resourceapi.ResourceClaim, 1), false, true), nil, "fail"},
		{"claim watch broke, no reason", waiter([]corev1.Pod{pending("")}, make([]resourceapi.ResourceClaim, 1), true, false), nil, "fail"},
		{"scheduled", waiter([]corev1.Pod{pending(x2), scheduled}, make([]resourceapi.ResourceClaim, 1), true, true), nil, "fail"},
		{"watch broke before the Pod, claim allocated", waiter(nil, []resourceapi.ResourceClaim{allocated}, false, true), nil, "fail"},
		{"claim allocated", waiter([]corev1.Pod{pending(x2)}, []resourceapi.ResourceClaim{allocated}, true, true), nil, "fail"},
		{"short of CPU", waiter([]corev1.Pod{pending("0/3 nodes are available: 1 node(s) had untolerated taint(s), 2 cannot allocate all claims, 1 Insufficient cpu.")},
			make([]resourceapi.ResourceClaim, 1), true, true), nil, "fail"},
		{"one device twice", waiter([]corev1.Pod{pending(x2)}, make([]resourceapi.ResourceClaim, 1), true, true),
			[]Relay{running("relay-1", "pool-a", "a0"), running("relay-2", "pool-a", "a0")}, "fail"},
		{"reserved for another Pod", waiter([]corev1.Pod{pending(x2)}, make([]resourceapi.ResourceClaim, 1), true, true), []Relay{other}, "fail"},
	} {
		if o := PendingReason(tc.w, tc.running, 2, 1); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// What was there after a watch broke can still fail the run.
func TestPendingReasonAfter(t *testing.T) {
	scheduled, allocated := pending(x2), running("relay-3", "pool-a", "a1").Claim
	scheduled.Spec.NodeName, allocated.Name = "worker", "relay-3-endpoint"
	for _, tc := range []struct {
		name  string
		after Relay
		want  runjson.JudgmentResult
	}{
		{"not read", Relay{}, "void"},
		{"still waiting", Relay{Pod: pending(x2)}, "void"},
		{"scheduled", Relay{Pod: scheduled}, "fail"},
		{"no reason", Relay{Pod: pending("")}, "fail"},
		{"claim allocated", Relay{Pod: pending(x2), Claim: allocated}, "fail"},
	} {
		w := waiter([]corev1.Pod{pending("")}, make([]resourceapi.ResourceClaim, 1), false, false)
		w.After = tc.after
		if o := PendingReason(w, nil, 2, 1); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
	// A watch that ran to the end saw what counts.
	w := waiter([]corev1.Pod{pending(x2)}, make([]resourceapi.ResourceClaim, 1), true, true)
	w.After = Relay{Pod: scheduled, Claim: allocated}
	if o := PendingReason(w, nil, 2, 1); o.Result != "holds" {
		t.Errorf("both watches whole: got %s %q, want holds", o.Result, o.Reasons)
	}
}

func TestClaimsOf(t *testing.T) {
	claim := func(version, pod string, uid types.UID) resourceapi.ResourceClaim {
		return resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{ResourceVersion: version, OwnerReferences: []metav1.OwnerReference{{Name: pod, UID: uid}}}}
	}
	claims := []resourceapi.ResourceClaim{claim("1", "relay-3", "u3"), claim("2", "relay-1", "u1"), claim("3", "relay-3", "u3"), claim("4", "relay-3", "u4"), {}}
	seen := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-3", UID: "u3"}}
	for _, tc := range []struct {
		name string
		pods []corev1.Pod
		want []string
	}{
		{"by UID", []corev1.Pod{seen}, []string{"1", "3"}},
		{"no Pod seen", nil, []string{"1", "3", "4"}},
	} {
		var got []string
		for _, cl := range claimsOf(claims, tc.pods, "relay-3") {
			got = append(got, cl.ResourceVersion)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got versions %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A reason names the watch that broke, and not the other one.
func TestWhichWatchBroke(t *testing.T) {
	for _, tc := range []struct {
		podsWhole, claimsWhole bool
		broke, whole           string
	}{
		{false, true, "Pod", "claim"},
		{true, false, "claim", "Pod"},
	} {
		w := waiter([]corev1.Pod{pending(x2)}, make([]resourceapi.ResourceClaim, 1), tc.podsWhole, tc.claimsWhole)
		event := []corev1.Event{{Message: k02Message}}
		for _, o := range []Observation{PendingReason(w, nil, 2, 1), WrongNode(made("relay-b", "worker2"), w, event, map[string]int{"worker2": 1}, "worker", "worker2", 3)} {
			got := fmt.Sprint(o.Reasons)
			if o.Result != "void" || !regexp.MustCompile("the watch of the .*"+tc.broke+".* broke").MatchString(got) || strings.Contains(got, tc.whole) {
				t.Errorf("%s: got %s %s, want only the watch of the %s", o.Kind, o.Result, got, tc.broke)
			}
		}
	}
}

func TestWatchBroke(t *testing.T) {
	seen := make([]corev1.Pod, 2)
	seen[1].ResourceVersion = "42"
	for _, tc := range []struct {
		seen  []corev1.Pod
		whole bool
		want  []runjson.Reason
	}{
		{seen, true, nil},
		{seen, false, []runjson.Reason{"observation-requirement/k: the watch of x broke after 2 versions, the last at resourceVersion 42"}},
		{nil, true, []runjson.Reason{"observation-requirement/k: the watch of x saw no version, whole true"}},
	} {
		c := check{kind: "k"}
		watchBroke(&c, "x", tc.seen, tc.whole)
		if !slices.Equal(c.void, tc.want) {
			t.Errorf("%d versions, whole %t: got %q, want %q", len(tc.seen), tc.whole, c.void, tc.want)
		}
	}
}
