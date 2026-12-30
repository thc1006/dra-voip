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

package g3

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// systemPod is a Pod of app whose container runs image.
func systemPod(app, name, image string) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "dra-voip-system", Name: name, Labels: map[string]string{"app.kubernetes.io/name": app}},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Image: image}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
}

// claim is relay's claim, allocated block on pool unless pool is empty.
func claim(relay, pool, block string) resourceapi.ResourceClaim {
	c := resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns1", Name: relay + "-endpoint"}}
	if pool != "" {
		c.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Driver: "dra.voip", Pool: pool, Device: block}}}}
	}
	return c
}

// stepCluster is X03's cluster, its relays on the base's image, with
// dra-voip-node on w and w2 and voip-controller running images, and
// relay-2's first Pod aborted.
func stepCluster(images [2]string) Cluster {
	c := cluster(controllerPod("c", 0))
	for i := range c.Relays {
		c.Relays[i].Spec.Containers = []corev1.Container{{Name: "relay", Image: "relay@sha256:b"}}
	}
	c.Claims = []resourceapi.ResourceClaim{claim("relay-1", "w", "b1"), claim("relay-2", "w2", "b1"), claim("relay-3", "", "")}
	c.Claims[1].Namespace, c.Claims[1].UID = "voip-ns2", "u2"
	c.Claims[1].OwnerReferences = []metav1.OwnerReference{{Kind: "Pod", Name: "relay-2.2"}}
	c.Relays = append(c.Relays, systemPod("dra-voip-node", "node-w", images[0]), systemPod("dra-voip-node", "node-w2", images[0]),
		systemPod("voip-controller", "vc-c", images[1]))
	c.Objects = []v1alpha1.Relay{{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns2", Name: "relay-2"},
		Status: v1alpha1.RelayStatus{PodUID: "2", AbortedPodUIDs: []string{"0"}}}}
	return c
}

var baseImages, headImages = [2]string{"node@sha256:b", "vc@sha256:b"}, [2]string{"node@sha256:h", "vc@sha256:h"}

// upgraded is a run from base to head in which each step ran from 20 s to
// 90 s into its lossless call of 180 s, and nothing else changed.
func upgraded(base, head [2]string) Upgrade {
	u := Upgrade{Base: base, Head: head, Schemas: [2]uint32{3, 3}, Marks: map[string]time.Time{}, Calls: map[string]runjson.Run{},
		Failed: map[string]string{}, After: map[string]Cluster{}}
	u.Before = stepCluster(u.Base)
	for i, s := range upgradeSteps {
		start := time.Unix(int64(1000+300*i), 0)
		var c runjson.Run
		c.Start, c.End = start, start.Add(185*time.Second)
		c.NGRequests = []runjson.NGRequest{{At: start.Add(time.Second), Command: "answer"}, {At: start.Add(180 * time.Second), Command: "delete"}}
		c.CaptureHealth = []runjson.CaptureHealth{wholeBridge(start.Add(180 * time.Second))}
		c.Smoke = []runjson.SmokeCheck{{Name: "run", OK: true}}
		c.Directions = []runjson.Direction{{From: "ua-a", To: "ua-b", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 9000}}},
			{From: "ua-b", To: "ua-a", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 9000}}}}
		u.Calls[s.name] = c
		u.Marks[s.name], u.Marks[s.name+"-done"] = start.Add(20*time.Second), start.Add(90*time.Second)
		images := u.Base
		if s.head {
			images = u.Head
		}
		u.After[s.name] = stepCluster(images)
	}
	return u
}

// rolledPast is a run whose rollback went from HEAD's schema 3 to a base
// that reads up to 2, and ended as docs/operations.md says: helm failed
// after the call, the base's dra-voip-node on w2 exited on its state
// database and its block b2 left the slices, while w, still on HEAD's
// dra-voip-node, publishes b1.
func rolledPast() Upgrade {
	u := upgraded(baseImages, headImages)
	u.Schemas = [2]uint32{2, 3}
	w2 := "w2"
	b2 := resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "slice-w2"}, Spec: resourceapi.ResourceSliceSpec{NodeName: &w2,
		Devices: []resourceapi.Device{{Name: "b2", Taints: []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Starting"}}}}}}
	u.Before.Slices = append(u.Before.Slices, b2)
	for _, name := range []string{"upgrade", "upgrade-2"} {
		c := u.After[name]
		c.Slices = append(c.Slices, b2)
		u.After[name] = c
	}
	u.Failed["rollback"] = "exit 1, Error: release dra-voip failed: resource DaemonSet/dra-voip-system/dra-voip-node not ready"
	u.Marks["rollback-done"] = u.Calls["rollback"].NGRequests[1].At.Add(2 * time.Minute)
	c := stepCluster(headImages)
	w := "w"
	c.Relays[3].Spec.NodeName, c.Relays[4].Spec.NodeName = "w", "w2"
	c.Relays[4].Spec.Containers[0].Image = baseImages[0]
	c.Relays[4].Status.ContainerStatuses[0] = corev1.ContainerStatus{RestartCount: 5,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 82,
			Message: "/var/lib/dra-voip/state.db: state database unreadable: schema 3, this binary reads [1 2]"}}}
	c.Slices = []resourceapi.ResourceSlice{{ObjectMeta: metav1.ObjectMeta{Name: "slice-w"}, Spec: resourceapi.ResourceSliceSpec{NodeName: &w,
		Devices: []resourceapi.Device{{Name: "b1", Taints: []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Starting"}}}}}}}
	u.After["rollback"] = c
	return u
}

func TestUpgradePrecondition(t *testing.T) {
	// The same rollback, from a base that reads HEAD's schema.
	unpast := rolledPast()
	unpast.Schemas = [2]uint32{3, 3}
	pastLate := rolledPast()
	pastLate.Marks["rollback"] = pastLate.Marks["rollback-done"]
	same := upgraded(baseImages, baseImages)
	sameNode := upgraded(baseImages, [2]string{baseImages[0], headImages[1]})
	sameController := upgraded(baseImages, [2]string{headImages[0], baseImages[1]})
	twoControllers := upgraded(baseImages, headImages)
	c2 := twoControllers.After["rollback"]
	c2.Relays = append(c2.Relays, systemPod("voip-controller", "vc-d", baseImages[1]))
	twoControllers.After["rollback"] = c2
	late := upgraded(baseImages, headImages)
	late.Marks["rollback-done"] = late.Calls["rollback"].NGRequests[1].At.Add(time.Second)
	unmarked := upgraded(baseImages, headImages)
	delete(unmarked.Marks, "upgrade-2")
	lost := upgraded(baseImages, headImages)
	lost.Calls["upgrade"].Smoke[0] = runjson.SmokeCheck{Name: "capture drops"}
	headFirst := upgraded(baseImages, headImages)
	headFirst.Before = stepCluster(headFirst.Head)
	stayed := upgraded(baseImages, headImages)
	stayed.After["upgrade-2"] = stepCluster(stayed.Base)
	// The rollback took dra-voip-node back but not voip-controller.
	half := upgraded(baseImages, headImages)
	half.After["rollback"] = stepCluster([2]string{half.Base[0], half.Head[1]})
	noController := upgraded(baseImages, headImages)
	c := stepCluster(noController.Head)
	c.Relays = c.Relays[:len(c.Relays)-1]
	noController.After["upgrade"] = c
	noNode := upgraded(baseImages, headImages)
	c = stepCluster(noNode.Base)
	c.Relays = append(c.Relays[:3], c.Relays[5])
	noNode.After["rollback"] = c
	noneBefore := upgraded(baseImages, headImages)
	noneBefore.Before.Relays = noneBefore.Before.Relays[:5]
	// dra-voip-node of the base refused HEAD's state after the rollback.
	stalled := upgraded(baseImages, headImages)
	stalled.Failed["rollback"] = "exit 1, Error: release dra-voip failed: resource DaemonSet/dra-voip-system/dra-voip-node not ready"
	for _, tc := range []struct {
		name string
		u    Upgrade
		want runjson.JudgmentResult
	}{
		{name: "each step during its call, with its build", u: upgraded(baseImages, headImages), want: "holds"},
		{name: "the rollback's helm failed", u: stalled, want: "fail"},
		{name: "a rollback past HEAD's schema", u: rolledPast(), want: "holds"},
		{name: "a rollback past HEAD's schema started after its call", u: pastLate, want: "void"},
		{name: "the same rollback, from a base that reads HEAD's schema", u: unpast, want: "fail"},
		{name: "the base is HEAD", u: same, want: "void"},
		{name: "the base's dra-voip-node is HEAD's", u: sameNode, want: "void"},
		{name: "the base's voip-controller is HEAD's", u: sameController, want: "void"},
		{name: "two voip-controller Pods after the rollback", u: twoControllers, want: "holds"},
		{name: "the rollback ended after its call", u: late, want: "void"},
		{name: "no mark of the second upgrade", u: unmarked, want: "void"},
		{name: "the upgrade's call lost its capture", u: lost, want: "holds"},
		{name: "HEAD's build before the first step", u: headFirst, want: "void"},
		{name: "the base's build after the second upgrade", u: stayed, want: "fail"},
		{name: "HEAD's voip-controller after the rollback", u: half, want: "fail"},
		{name: "no voip-controller after the upgrade", u: noController, want: "holds"},
		{name: "no dra-voip-node after the rollback", u: noNode, want: "holds"},
		{name: "no voip-controller before the first step", u: noneBefore, want: "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradePrecondition(tc.u); got.Result != tc.want {
				t.Errorf("UpgradePrecondition() = %s %q, want %s", got.Result, got.Reasons, tc.want)
			}
		})
	}
}

// upgradedTwo is upgraded without relay-3.
func upgradedTwo() Upgrade {
	u := upgraded(baseImages, headImages)
	two := func(c Cluster) Cluster {
		c.Relays, c.Claims = slices.Delete(c.Relays, 2, 3), c.Claims[:2]
		return c
	}
	u.Before = two(u.Before)
	for s, c := range u.After {
		u.After[s] = two(c)
	}
	return u
}

func TestUpgradeRelaysKept(t *testing.T) {
	remade := upgraded(baseImages, headImages)
	remade.After["rollback"].Relays[0].UID = "u-9"
	placed := upgraded(baseImages, headImages)
	placed.After["upgrade-2"].Relays[2].Spec.NodeName = "w"
	throughout := upgraded(baseImages, headImages)
	throughout.Before.Relays[2].Spec.NodeName = "w"
	for _, c := range throughout.After {
		c.Relays[2].Spec.NodeName = "w"
	}
	forgot := upgraded(baseImages, headImages)
	forgot.After["upgrade"].Ledgers[1].Data = map[string]string{}
	two := upgradedTwo()
	made := upgradedTwo()
	made.After["upgrade"] = upgraded(baseImages, headImages).After["upgrade"]
	lost := upgraded(baseImages, headImages)
	lost.After["upgrade"] = two.After["upgrade"]
	for _, tc := range []struct {
		name string
		u    Upgrade
		want runjson.JudgmentResult
	}{
		{name: "kept", u: upgraded(baseImages, headImages), want: "holds"},
		{name: "relay-1 made again after the rollback", u: remade, want: "fail"},
		{name: "relay-3 placed after the second upgrade", u: placed, want: "fail"},
		{name: "relay-3 on a node from before the first step", u: throughout, want: "fail"},
		{name: "a ledger emptied by the upgrade", u: forgot, want: "fail"},
		{name: "no relay-3 throughout, as on the lab", u: two, want: "holds"},
		{name: "relay-3 made by the upgrade", u: made, want: "fail"},
		{name: "relay-3 gone after the upgrade", u: lost, want: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradeRelaysKept(tc.u); got.Result != tc.want {
				t.Errorf("UpgradeRelaysKept() = %s %q, want %s", got.Result, got.Reasons, tc.want)
			}
		})
	}
}

func TestUpgradeBlocksKept(t *testing.T) {
	raised := upgraded(baseImages, headImages)
	raised.After["upgrade"].Epochs[0].Spec.Epoch = "e2"
	quarantined := upgraded(baseImages, headImages)
	c := quarantined.After["rollback"]
	c.Quarantines = []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"}, Spec: v1alpha1.BlockQuarantineSpec{Block: "b1"}}}
	quarantined.After["rollback"] = c
	// relay-3's claim got relay-1's block after the second upgrade.
	twice := upgraded(baseImages, headImages)
	twice.After["upgrade-2"].Claims[2] = claim("relay-3", "w", "b1")
	// A block in two claims from the start, which no step changed.
	twiceBefore := upgraded(baseImages, headImages)
	twiceBefore.Before.Claims[2] = claim("relay-3", "w2", "b1")
	for _, c := range twiceBefore.After {
		c.Claims[2] = claim("relay-3", "w2", "b1")
	}
	twiceUpgrade := upgraded(baseImages, headImages)
	twiceUpgrade.After["upgrade"].Claims[2] = claim("relay-3", "w", "b1")
	twiceRollback := upgraded(baseImages, headImages)
	twiceRollback.After["rollback"].Claims[2] = claim("relay-3", "w2", "b1")
	// relay-3's claim got a block of its own while its Pod stayed Pending.
	allocatedLater := upgraded(baseImages, headImages)
	allocatedLater.After["rollback"].Claims[2] = claim("relay-3", "w", "b9")
	moved := upgraded(baseImages, headImages)
	moved.After["upgrade"].Claims[0] = claim("relay-1", "w", "b2")
	oneThroughout := upgraded(baseImages, headImages)
	oneThroughout.Before.Claims = oneThroughout.Before.Claims[1:]
	for name, c := range oneThroughout.After {
		c.Claims = c.Claims[1:]
		oneThroughout.After[name] = c
	}
	oneClaim := upgraded(baseImages, headImages)
	oneClaim.Before.Claims = oneClaim.Before.Claims[1:]
	noClaims := upgraded(baseImages, headImages)
	noClaims.Before.Claims = nil
	for name, c := range noClaims.After {
		c.Claims = nil
		noClaims.After[name] = c
	}
	unpastBlocks := rolledPast()
	unpastBlocks.Schemas = [2]uint32{3, 3}
	pastTwice := rolledPast()
	pastTwice.After["rollback"].Claims[2] = claim("relay-3", "w", "b1")
	// The same block name on another node is another device.
	samename := upgraded(baseImages, headImages)
	samename.Before.Claims[2] = claim("relay-3", "w3", "b1")
	for _, c := range samename.After {
		c.Claims[2] = claim("relay-3", "w3", "b1")
	}
	empty := upgraded(baseImages, headImages)
	empty.Before.Epochs, empty.Before.Slices = nil, nil
	for name, c := range empty.After {
		c.Epochs, c.Slices = nil, nil
		empty.After[name] = c
	}
	for _, tc := range []struct {
		name string
		u    Upgrade
		want runjson.JudgmentResult
	}{
		{name: "kept", u: upgraded(baseImages, headImages), want: "holds"},
		{name: "the epoch changed by the upgrade", u: raised, want: "fail"},
		{name: "a quarantine after the rollback", u: quarantined, want: "fail"},
		{name: "a block in two claims after the second upgrade", u: twice, want: "fail"},
		{name: "a block in two claims before the first step", u: twiceBefore, want: "fail"},
		{name: "a block in two claims after the upgrade", u: twiceUpgrade, want: "fail"},
		{name: "a block in two claims after the rollback", u: twiceRollback, want: "fail"},
		{name: "relay-3's claim allocated after the rollback", u: allocatedLater, want: "fail"},
		{name: "one allocated claim before the first step", u: oneClaim, want: "fail"},
		{name: "relay-1's claim on another block after the upgrade", u: moved, want: "fail"},
		{name: "one allocated claim throughout", u: oneThroughout, want: "void"},
		{name: "no claims at all", u: noClaims, want: "void"},
		{name: "relay-3 on a block of another node", u: samename, want: "holds"},
		{name: "nothing before the first step", u: empty, want: "void"},
		{name: "w2 unpublished by a rollback past HEAD's schema", u: rolledPast(), want: "holds"},
		{name: "the same, from a base that reads HEAD's schema", u: unpastBlocks, want: "fail"},
		{name: "a block in two claims after a rollback past HEAD's schema", u: pastTwice, want: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradeBlocksKept(tc.u); got.Result != tc.want {
				t.Errorf("UpgradeBlocksKept() = %s %q, want %s", got.Result, got.Reasons, tc.want)
			}
		})
	}
}

func TestUpgradePodsRunning(t *testing.T) {
	// dra-voip-node refused its state database after the rollback, and
	// kubelet restarted it.
	refused := upgraded(baseImages, headImages)
	cs := &refused.After["rollback"].Relays[3].Status.ContainerStatuses[0]
	cs.RestartCount, cs.LastTerminationState.Terminated = 1, &corev1.ContainerStateTerminated{ExitCode: 1}
	waiting := upgraded(baseImages, headImages)
	waiting.After["upgrade"].Relays[4].Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	unstarted := upgraded(baseImages, headImages)
	unstarted.After["upgrade-2"].Relays[3].Status.ContainerStatuses = nil
	fewer := upgraded(baseImages, headImages)
	c := fewer.After["upgrade-2"]
	c.Relays = append(c.Relays[:4:4], c.Relays[5])
	fewer.After["upgrade-2"] = c
	// voip-controller crashed after the upgrade, though helm --wait returned.
	crashing := upgraded(baseImages, headImages)
	cs = &crashing.After["upgrade"].Relays[5].Status.ContainerStatuses[0]
	cs.RestartCount, cs.State = 5, corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	restartedController := upgraded(baseImages, headImages)
	restartedController.After["upgrade-2"].Relays[5].Status.ContainerStatuses[0].RestartCount = 1
	noController := upgraded(baseImages, headImages)
	c = noController.After["rollback"]
	c.Relays = c.Relays[:5]
	noController.After["rollback"] = c
	unpastNodes := rolledPast()
	unpastNodes.Schemas = [2]uint32{3, 3}
	// The second upgrade did not recover the node.
	unrecovered := rolledPast()
	unrecovered.After["upgrade-2"].Relays[4].Status.ContainerStatuses[0].RestartCount = 6
	// voip-controller crashed after a rollback past HEAD's schema.
	pastCrash := rolledPast()
	pastCrash.After["rollback"].Relays[5].Status.ContainerStatuses[0].RestartCount = 2
	none := upgraded(baseImages, headImages)
	none.Before.Relays = append(none.Before.Relays[:3:3], none.Before.Relays[5])
	for name, c := range none.After {
		c.Relays = append(c.Relays[:3:3], c.Relays[5])
		none.After[name] = c
	}
	for _, tc := range []struct {
		name string
		u    Upgrade
		want runjson.JudgmentResult
	}{
		{name: "each node ran without a restart", u: upgraded(baseImages, headImages), want: "holds"},
		{name: "restarted after the rollback", u: refused, want: "fail"},
		{name: "waiting after the upgrade", u: waiting, want: "fail"},
		{name: "not started after the second upgrade", u: unstarted, want: "fail"},
		{name: "one node fewer after the second upgrade", u: fewer, want: "fail"},
		{name: "voip-controller crashing after the upgrade", u: crashing, want: "fail"},
		{name: "voip-controller restarted after the second upgrade", u: restartedController, want: "fail"},
		{name: "no voip-controller after the rollback", u: noController, want: "fail"},
		{name: "w2 refused in a rollback past HEAD's schema", u: rolledPast(), want: "holds"},
		{name: "the same, from a base that reads HEAD's schema", u: unpastNodes, want: "fail"},
		{name: "w2 still restarting after the second upgrade", u: unrecovered, want: "fail"},
		{name: "voip-controller restarted after a rollback past HEAD's schema", u: pastCrash, want: "fail"},
		{name: "no dra-voip-node at all", u: none, want: "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradePodsRunning(tc.u); got.Result != tc.want {
				t.Errorf("UpgradePodsRunning() = %s %q, want %s", got.Result, got.Reasons, tc.want)
			}
		})
	}
}

func TestUpgradeAbortedKept(t *testing.T) {
	never := upgraded(baseImages, headImages)
	for _, c := range append(slices.Collect(maps.Values(never.After)), never.Before) {
		c.Objects[0].Status.AbortedPodUIDs = nil
	}
	noUID := upgraded(baseImages, headImages)
	noUID.Before.Objects[0].Status.PodUID = ""
	for _, c := range noUID.After {
		c.Objects[0].Status.PodUID = ""
	}
	again := upgraded(baseImages, headImages)
	again.After["rollback"].Objects[0].Status.AbortedPodUIDs = []string{"0", "2"}
	moved := upgraded(baseImages, headImages)
	moved.After["upgrade-2"].Objects[0].Status.PodUID = "9"
	for _, tc := range []struct {
		name string
		u    Upgrade
		want runjson.JudgmentResult
	}{
		{name: "kept", u: upgraded(baseImages, headImages), want: "holds"},
		{name: "relay-2.2 runs and the Relay lists no aborted Pod", u: never, want: "fail"},
		{name: "relay-2.2 runs and the Relay has no Pod UID", u: noUID, want: "fail"},
		{name: "relay-2.2 aborted by the base", u: again, want: "fail"},
		{name: "another Pod after the second upgrade", u: moved, want: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradeAbortedKept(tc.u); got.Result != tc.want {
				t.Errorf("UpgradeAbortedKept() = %s %q, want %s", got.Result, got.Reasons, tc.want)
			}
		})
	}
}

func TestUpgradeSchemaRefusal(t *testing.T) {
	publishing := rolledPast()
	c := publishing.After["rollback"]
	c.Slices = append(c.Slices, publishing.Before.Slices[1])
	publishing.After["rollback"] = c
	// A slice of the refusing node with no device is no block published.
	emptied := rolledPast()
	c = emptied.After["rollback"]
	c.Slices = append(c.Slices, resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "slice-w2"},
		Spec: resourceapi.ResourceSliceSpec{NodeName: new("w2")}})
	emptied.After["rollback"] = c
	succeeded := rolledPast()
	succeeded.Failed["rollback"] = ""
	// The base's dra-voip-node ended for another reason.
	otherExit := rolledPast()
	otherExit.After["rollback"].Relays[4].Status.ContainerStatuses[0].LastTerminationState.Terminated.ExitCode = 1
	otherMessage := rolledPast()
	otherMessage.After["rollback"].Relays[4].Status.ContainerStatuses[0].LastTerminationState.Terminated.Message = "panic"
	// The exit on the state database came from HEAD's dra-voip-node.
	head := rolledPast()
	head.After["rollback"].Relays[4].Spec.Containers[0].Image = headImages[0]
	// The container is still terminated, not yet waiting to restart.
	terminated := rolledPast()
	cs := &terminated.After["rollback"].Relays[4].Status.ContainerStatuses[0]
	cs.State, cs.LastTerminationState = cs.LastTerminationState, corev1.ContainerState{}
	for _, tc := range []struct {
		name string
		u    Upgrade
		want runjson.JudgmentResult
	}{
		{name: "as documented", u: rolledPast(), want: "holds"},
		{name: "the refusing node keeps publishing", u: publishing, want: "fail"},
		{name: "the refusing node's slice is empty", u: emptied, want: "holds"},
		{name: "helm rollback succeeded", u: succeeded, want: "fail"},
		{name: "exit 1", u: otherExit, want: "fail"},
		{name: "another message", u: otherMessage, want: "fail"},
		{name: "HEAD's dra-voip-node", u: head, want: "fail"},
		{name: "terminated now", u: terminated, want: "holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradeSchemaRefusal(tc.u); got.Result != tc.want {
				t.Errorf("UpgradeSchemaRefusal() = %s %q, want %s", got.Result, got.Reasons, tc.want)
			}
		})
	}
}

// relay-2's first claim, made at 100 s, and what dra-voip-node records of it
// and of relay-2.2's.
const (
	firstClaim  = `{"metadata":{"uid":"u1","creationTimestamp":"1970-01-01T00:01:40Z"}}`
	unprepared1 = `unprepare-result {"claim":"u1"}`
	revoked1    = `prepare-result {"claim":"u1","error":"ClaimRevoked: claim u1 was unprepared","retry":false}`
	prepared1   = `prepare-result {"claim":"u1","cdiID":"dra.voip/endpoint=claim-u1"}`
	prepared2   = `prepare-result {"claim":"u2","cdiID":"dra.voip/endpoint=claim-u2"}`
)

// baseLog is the log of a base's dra-voip-node that started at 90 s and recorded
// evs, each a kind and its data. An empty one was lost.
func baseLog(evs ...string) string {
	b := "I1229 00:00:00.000000 1 main.go:1] a line of another kind\n"
	for i, e := range slices.Concat([]string{`self-check {"failed":null}`}, evs) {
		if kind, data, ok := strings.Cut(e, " "); ok {
			at := time.Unix(int64(90+i), 0)
			b += fmt.Sprintf("%s{\"seq\":%d,\"process\":\"P\",\"bootID\":\"B\",\"boottime\":%d,\"realtime\":%d,\"kind\":%q,\"data\":%s}\n",
				events.Prefix, i+1, at.UnixNano(), at.UnixNano(), kind, data)
		}
	}
	return b
}

// upgrade-first-refused is judged alike in a run with steps and in one that
// ended at relay-2.
func TestUpgradeFirstRefused(t *testing.T) {
	t.Parallel()
	good := baseLog(unprepared1, revoked1, revoked1, unprepared1, prepared2)
	for _, tc := range []struct {
		name  string
		log   string
		claim string // firstClaim if empty
		want  runjson.JudgmentResult
		why   string
	}{
		{name: "refused", log: good, want: "holds"},
		{name: "prepared after the Unprepare", log: baseLog(unprepared1, prepared1), want: "fail", why: "gave dra.voip/endpoint=claim-u1 after its Unprepare"},
		{name: "prepared after a refusal", log: baseLog(unprepared1, revoked1, prepared1), want: "fail", why: "after its Unprepare"},
		{name: "prepared before and after the Unprepare", log: baseLog(prepared1, unprepared1, prepared1), want: "fail", why: "after its Unprepare"},
		{name: "prepared after the Unprepare, the log cut", log: baseLog(unprepared1, prepared1) + "unable to retrieve", want: "fail", why: "node-before.log: "},
		{name: "prepared after the Unprepare, an event lost", log: baseLog(unprepared1, "", prepared1), want: "fail", why: "not whole"},
		{name: "prepared before the Unprepare", log: baseLog(prepared1, unprepared1, revoked1), want: "void", why: "no Unprepare of claim u1 succeeded before"},
		{name: "the Unprepare failed", log: baseLog(`unprepare-result {"claim":"u1","error":"busy"}`, prepared1), want: "void", why: "no Unprepare of claim u1"},
		{name: "no Prepare", log: baseLog(unprepared1, prepared2), want: "void", why: "no Prepare of claim u1"},
		{name: "refused for another reason", log: baseLog(unprepared1, `prepare-result {"claim":"u1","error":"BlockHeld: b1"}`), want: "void", why: "not ClaimRevoked"},
		{name: "an event lost", log: baseLog(unprepared1, revoked1, "", prepared2), want: "void", why: "not whole"},
		{name: "a record from after the claim", log: good, claim: strings.Replace(firstClaim, "01:40", "01:20", 1), want: "void", why: "begins after the claim"},
		{name: "the log empty", want: "void", why: "no events"},
		{name: "the log cut", log: good[:len(good)-9], want: "void", why: "node-before.log: "},
		{name: "the claim cut", log: good, claim: firstClaim[:20], want: "void", why: "claim-relay-2.json: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, dir := range []string{writeUpgrade(t, upgraded(baseImages, headImages)), writeStop(t, nil, nil)} {
				for name, s := range map[string]string{"node-before.log": tc.log, "claim-relay-2.json": cmp.Or(tc.claim, firstClaim)} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				obs, err := JudgeUpgrade(dir)
				i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "upgrade-first-refused" })
				if err != nil || i < 0 || obs[i].Result != tc.want || !strings.Contains(fmt.Sprint(obs[i].Reasons), tc.why) {
					t.Errorf("JudgeUpgrade() = %+v, %v, want upgrade-first-refused %s with %q", obs, err, tc.want, tc.why)
				}
			}
		})
	}
}

// The log of a run with steps has to go on past relay-2's first claim.
func TestUpgradeFirstRefusedEndsEarly(t *testing.T) {
	t.Parallel()
	const prepare1 = `prepare {"claims":["u1"]}`
	for name, log := range map[string]string{
		"after a refusal":                      baseLog(unprepared1, revoked1),
		"after another claim's Prepare":        baseLog(unprepared1, revoked1, `prepare-result {"claim":"u3","cdiID":"dra.voip/endpoint=claim-u3"}`),
		"after a refusal of relay-2.2":         baseLog(unprepared1, revoked1, `prepare-result {"claim":"u2","error":"BlockHeld: b1"}`),
		"in a later Prepare of the claim":      baseLog(unprepared1, revoked1, prepared2, prepare1),
		"after a later Unprepare of the claim": baseLog(unprepared1, revoked1, prepared2, unprepared1),
	} {
		dir := writeUpgrade(t, upgraded(baseImages, headImages))
		if err := os.WriteFile(filepath.Join(dir, "node-before.log"), []byte(log), 0o644); err != nil {
			t.Fatal(err)
		}
		if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" || !strings.Contains(fmt.Sprint(obs), "no Prepare of relay-2.2's claim after") {
			t.Errorf("JudgeUpgrade() with a log that ends %s = %s %+v, %v, want INVALID for want of relay-2.2's Prepare", name, verdict(obs), obs, err)
		}
	}
}

// writeUpgrade writes the files of upgrade.sh for u.
func writeUpgrade(t *testing.T, u Upgrade) string {
	t.Helper()
	dir := t.TempDir()
	writeCluster(t, dir, "before", u.Before)
	var marks strings.Builder
	for name, at := range u.Marks {
		fmt.Fprintf(&marks, "%s\t%d.%09d\n", name, at.Unix(), at.Nanosecond())
	}
	files := map[string]string{"marks.tsv": marks.String(), "schemas.txt": fmt.Sprintf("%d %d\n", u.Schemas[0], u.Schemas[1]),
		"digests-base.txt":   u.Base[0] + "\n" + u.Base[1] + "\nrelay@sha256:b\n",
		"digests.txt":        u.Head[0] + "\n" + u.Head[1] + "\nrelay@sha256:h\nrtpengine@sha256:r\n",
		"claim-relay-2.json": firstClaim, "node-before.log": baseLog(unprepared1, revoked1, unprepared1, prepared2)}
	for name, call := range u.Calls {
		writeCluster(t, dir, name, u.After[name])
		files["call-"+name+"/run.json"] = string(wholeRun(t, call))
		files["helm-"+name+"-rc.txt"], files["helm-"+name+".log"] = "0\n", ""
		if u.Failed[name] != "" {
			files["helm-"+name+"-rc.txt"], files["helm-"+name+".log"] = "1\n", "Error: release dra-voip failed\ncontext deadline exceeded\n"
		}
	}
	for name, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestJudgeUpgrade(t *testing.T) {
	t.Parallel()
	obs, err := JudgeUpgrade(writeUpgrade(t, upgraded(baseImages, headImages)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"upgrade-precondition", "upgrade-media-upgrade", "upgrade-media-rollback", "upgrade-media-upgrade-2",
		"upgrade-relays-kept", "upgrade-blocks-kept", "upgrade-pods-running", "upgrade-aborted-kept", "upgrade-first-refused"}
	if len(obs) != len(want) {
		t.Fatalf("JudgeUpgrade() = %d observations %+v, want %q", len(obs), obs, want)
	}
	for i, o := range obs {
		if o.Kind != want[i] || o.Result != "holds" {
			t.Errorf("observation %d = %s %s %q, want %s holds", i, o.Kind, o.Result, o.Reasons, want[i])
		}
	}

	if obs, err = JudgeUpgrade(writeUpgrade(t, rolledPast())); err != nil || verdict(obs) != "PASS" || obs[len(obs)-1].Kind != "upgrade-schema-refusal" {
		t.Errorf("JudgeUpgrade() of a rollback past HEAD's schema = %s %+v, %v, want PASS ending with upgrade-schema-refusal", verdict(obs), obs, err)
	}

	u := upgraded(baseImages, headImages)
	c := u.Calls["rollback"]
	c.Directions[1].Loss.EndToEnd.Lost = 3
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" || obs[2].Result != "fail" {
		t.Errorf("JudgeUpgrade() of a rollback whose call lost 3 packets = %s %+v, %v, want FAIL by upgrade-media-rollback", verdict(obs), obs, err)
	}

	u = upgraded(baseImages, headImages)
	u.After["upgrade-2"].Claims[2] = claim("relay-3", "w", "b1")
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" || obs[5].Kind != "upgrade-blocks-kept" || obs[5].Result != "fail" {
		t.Errorf("JudgeUpgrade() of relay-3 given relay-1's block = %s %+v, %v, want FAIL by upgrade-blocks-kept", verdict(obs), obs, err)
	}

	late := u.Calls["rollback"].NGRequests[1].At.Add(time.Second)
	u.Marks["rollback-done"] = late
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() of relay-3 given relay-1's block, and a rollback that ended late = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}
	u = upgraded(baseImages, headImages)
	u.Marks["rollback-done"] = late
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "INVALID" || obs[0].Kind != "upgrade-precondition" {
		t.Errorf("JudgeUpgrade() of a rollback that ended late = %s %+v, %v, want INVALID", verdict(obs), obs, err)
	}
	c = u.Calls["upgrade"]
	c.Directions[0].Loss.EndToEnd.Lost = 3
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() of an upgrade whose call lost 3 packets, and a rollback that ended late = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}
	c.Directions[0].Loss.EndToEnd.Lost = 0

	past := rolledPast()
	past.Marks["upgrade-done"], past.Failed["rollback"] = past.Calls["upgrade"].NGRequests[1].At.Add(time.Second), ""
	if obs, err = JudgeUpgrade(writeUpgrade(t, past)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() of a rollback past the schema that succeeded, and an upgrade that ended late = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}

	made := u.After["rollback"]
	made.Relays = slices.Clone(made.Relays)
	made.Relays[0].UID = "made-again"
	u.After["rollback"] = made
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() of a relay Pod made again, and a rollback that ended late = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}

	u = upgraded(baseImages, headImages)
	u.Marks["rollback-done"] = late
	u.After["rollback"].Objects[0].Status.AbortedPodUIDs = []string{"0", "2"}
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" || obs[0].Kind != "upgrade-steps" {
		t.Errorf("JudgeUpgrade() of relay-2 aborted again, and a rollback that ended late = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}

	u = upgraded(baseImages, headImages)
	c = u.Calls["upgrade"]
	c.Smoke[0] = runjson.SmokeCheck{Name: "capture drops"}
	after := u.After["rollback"]
	after.Relays = after.Relays[:5]
	u.After["rollback"] = after
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() without voip-controller, and a capture with drops = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}

	// The base's voip-controller stays beside HEAD's.
	u = upgraded(baseImages, headImages)
	after = u.After["upgrade"]
	after.Relays = append(slices.Clone(after.Relays), u.Before.Relays[5])
	u.After["upgrade"] = after
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" || obs[0].Kind != "upgrade-precondition" {
		t.Errorf("JudgeUpgrade() with the base's voip-controller beside HEAD's = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}

	u = upgraded(baseImages, headImages)
	u.Failed["upgrade-2"] = "set"
	obs, err = JudgeUpgrade(writeUpgrade(t, u))
	if want := "helm of the upgrade-2 failed: exit 1, Error: release dra-voip failed context deadline exceeded"; err != nil || len(obs) == 0 ||
		len(obs[0].Reasons) == 0 || !strings.HasSuffix(string(obs[0].Reasons[0]), want) {
		t.Errorf("JudgeUpgrade() of a second upgrade whose helm failed = %+v, %v, want its precondition to end with %q", obs, err, want)
	}

	dir := writeUpgrade(t, upgraded(baseImages, headImages))
	if err := os.WriteFile(filepath.Join(dir, "helm-rollback-rc.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err = JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" || !strings.Contains(fmt.Sprint(obs[0].Reasons), "helm-rollback-rc.txt: ") {
		t.Errorf("JudgeUpgrade() with an empty exit code = %+v, %v, want INVALID for helm-rollback-rc.txt", obs, err)
	}
	dir = writeUpgrade(t, upgraded(baseImages, headImages))
	if err := os.WriteFile(filepath.Join(dir, "schemas.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err = JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" || !strings.Contains(string(obs[0].Reasons[0]), "schemas.txt") {
		t.Errorf("JudgeUpgrade() with one schema = %+v, %v, want INVALID for schemas.txt", obs, err)
	}
	dir = writeUpgrade(t, upgraded(baseImages, headImages))
	if err := os.WriteFile(filepath.Join(dir, "helm-upgrade-rc.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err = JudgeUpgrade(dir); err != nil || len(obs) == 0 || obs[0].Result != "fail" || !strings.Contains(string(obs[0].Reasons[0]), "exit 2") {
		t.Errorf("JudgeUpgrade() of an upgrade whose helm exited 2 = %+v, %v, want its precondition to fail on exit 2", obs, err)
	}

	dir = writeUpgrade(t, upgraded(baseImages, headImages))
	call := filepath.Join(dir, "call-upgrade-2", "run.json")
	withoutLost(t, call)
	if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("JudgeUpgrade() with a second call without lost = %s %+v, %v, want INVALID", verdict(obs), obs, err)
	}
	if err := os.Remove(call); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("JudgeUpgrade() without the second upgrade's call = %s %+v, %v, want INVALID", verdict(obs), obs, err)
	}
	lossy := upgraded(baseImages, headImages)
	lossy.Calls["upgrade"].Directions[0].Loss.EndToEnd.Lost = 1
	dir = writeUpgrade(t, lossy)
	withoutLost(t, filepath.Join(dir, "call-upgrade-2", "run.json"))
	if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() with a loss in the first call and none read of the second = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "digests.txt"), []byte("node@sha256:h\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err = JudgeUpgrade(dir); err != nil || !strings.Contains(fmt.Sprint(obs[0].Reasons), "1 images") {
		t.Errorf("JudgeUpgrade() with one image of HEAD = %+v, %v, want its precondition to have 1 images", obs, err)
	}
}

// A list without items hides no change that it would show.
func TestUpgradeNoItems(t *testing.T) {
	stayed := upgraded(baseImages, headImages)
	stayed.After["upgrade"] = stepCluster(baseImages)
	gone := upgraded(baseImages, headImages)
	for name, c := range gone.After {
		c.Epochs = nil
		gone.After[name] = c
	}
	publishing := rolledPast()
	c := publishing.After["rollback"]
	c.Slices = append(c.Slices, publishing.Before.Slices[1])
	publishing.After["rollback"] = c
	type test struct {
		file, kind string
		u          Upgrade
	}
	tests := []test{
		{"relays-upgrade.json", "upgrade-precondition", stayed},
		{"relayepochs-before.json", "upgrade-blocks-kept", gone},
		{"resourceslices-rollback.json", "upgrade-schema-refusal", publishing},
	}
	for _, when := range []string{"before", "upgrade", "rollback", "upgrade-2"} {
		changed := upgraded(baseImages, headImages)
		c := &changed.Before
		if when != "before" {
			after := changed.After[when]
			c = &after
		}
		c.Claims[0], c.Objects[0].Status.PodUID = claim("relay-1", "w", "b2"), "9"
		tests = append(tests, test{"resourceclaims-" + when + ".json", "upgrade-blocks-kept", changed},
			test{"relayobjects-" + when + ".json", "upgrade-aborted-kept", changed})
	}
	for _, tc := range tests {
		dir := writeUpgrade(t, tc.u)
		for _, want := range []runjson.JudgmentResult{"fail", "void"} {
			if want == "void" {
				writeFile(t, filepath.Join(dir, tc.file), "{}")
			}
			obs, err := JudgeUpgrade(dir)
			i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == tc.kind })
			if err != nil || i < 0 || obs[i].Result != want || want == "void" && !strings.Contains(fmt.Sprint(obs[i].Reasons), tc.file) {
				t.Errorf("JudgeUpgrade() of %s = %+v, %v, want %s %s", tc.file, obs, err, tc.kind, want)
			}
		}
	}
}

// A file that cannot be read voids what is judged from it, and what the
// other steps show still fails the run.
func TestJudgeUpgradeUnread(t *testing.T) {
	t.Parallel()
	const pre, relays, blocks, pods = "upgrade-precondition", "upgrade-relays-kept", "upgrade-blocks-kept", "upgrade-pods-running"
	const aborted, first = "upgrade-aborted-kept", "upgrade-first-refused"
	for file, want := range map[string][]string{
		"digests-base.txt":                {pre},
		"digests.txt":                     {pre},
		"schemas.txt":                     {pre, blocks, pods},
		"marks.tsv":                       {pre},
		"helm-upgrade-rc.txt":             {pre},
		"helm-rollback-rc.txt":            {pre},
		"helm-upgrade-2-rc.txt":           {pre},
		"relays-before.json":              {pre, relays, pods},
		"ledgers-before.json":             {relays},
		"relayepochs-before.json":         {blocks},
		"resourceslices-before.json":      {blocks},
		"blockquarantines-before.json":    {blocks},
		"resourceclaims-before.json":      {blocks, first},
		"relays-rollback.json":            {pre, relays, pods},
		"ledgers-rollback.json":           {relays},
		"relayepochs-rollback.json":       {blocks},
		"resourceslices-upgrade.json":     {blocks},
		"blockquarantines-upgrade-2.json": {blocks},
		"resourceclaims-upgrade-2.json":   {blocks},
		"relayobjects-before.json":        {aborted},
		"relayobjects-rollback.json":      {aborted},
		"claim-relay-2.json":              {first},
		"node-before.log":                 {first},
	} {
		dir := writeUpgrade(t, upgraded(baseImages, headImages))
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
		obs, err := JudgeUpgrade(dir)
		var got []string
		for _, o := range obs {
			if o.Result != "holds" {
				got = append(got, o.Kind)
			}
		}
		if err != nil || !slices.Equal(got, want) || verdict(obs) != "INVALID" {
			t.Errorf("JudgeUpgrade() without %s = %s %+v, %v, want INVALID and only %q void", file, verdict(obs), obs, err, want)
		}
	}

	for _, step := range []string{"before", "upgrade"} {
		dir := writeUpgrade(t, upgraded(baseImages, headImages))
		writeFile(t, filepath.Join(dir, "blockquarantines-"+step+".json"), "{}")
		if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" {
			t.Errorf("JudgeUpgrade() without a list of the BlockQuarantines in %s = %s %+v, %v, want INVALID", step, verdict(obs), obs, err)
		}
	}

	// The script stopped after the first step, which made a relay Pod again.
	u := upgraded(baseImages, headImages)
	made := u.After["upgrade"]
	made.Relays = slices.Clone(made.Relays)
	made.Relays[0].UID = "made-again"
	u.After["upgrade"] = made
	dir := writeUpgrade(t, u)
	for _, step := range []string{"rollback", "upgrade-2"} {
		files, err := filepath.Glob(filepath.Join(dir, "*-"+step+"*"))
		if err != nil || len(files) == 0 {
			t.Fatal(files, err)
		}
		for _, f := range files {
			if err := os.RemoveAll(f); err != nil {
				t.Fatal(err)
			}
		}
	}
	if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "FAIL" || obs[4].Result != "fail" {
		t.Errorf("JudgeUpgrade() of a relay Pod made again by the last step that ran = %s %+v, %v, want FAIL by %s", verdict(obs), obs, err, relays)
	}

	// A rollback past the schema is not known to have failed without
	// helm's exit code, nor to have been past it without the schemas, nor
	// to have been refused without the Pods or the base's images.
	for _, file := range []string{"helm-rollback-rc.txt", "schemas.txt", "relays-rollback.json", "digests-base.txt"} {
		dir = writeUpgrade(t, rolledPast())
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
		if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" {
			t.Errorf("JudgeUpgrade() of a rollback past the schema without %s = %s %+v, %v, want INVALID", file, verdict(obs), obs, err)
		}
	}

	// An exit code that is not a number says neither that helm failed nor
	// that it did not.
	for name, u := range map[string]Upgrade{"past the schema": rolledPast(), "within it": upgraded(baseImages, headImages)} {
		for _, rc := range []string{"", "error\n"} {
			dir = writeUpgrade(t, u)
			if err := os.WriteFile(filepath.Join(dir, "helm-rollback-rc.txt"), []byte(rc), 0o644); err != nil {
				t.Fatal(err)
			}
			if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" {
				t.Errorf("JudgeUpgrade() of a rollback %s with exit code %q = %s %+v, %v, want INVALID", name, rc, verdict(obs), obs, err)
			}
		}
	}

	// helm's exit code is given without its output.
	u = upgraded(baseImages, headImages)
	u.Failed["upgrade"] = "set"
	dir = writeUpgrade(t, u)
	if err := os.Remove(filepath.Join(dir, "helm-upgrade.log")); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeUpgrade(dir); err != nil || !strings.Contains(fmt.Sprint(obs[0].Reasons), "exit 1, open ") {
		t.Errorf("JudgeUpgrade() without the output of a failed helm = %+v, %v, want its exit code", obs, err)
	}
	// Only the rollback can have been past the schema.
	if err := os.Remove(filepath.Join(dir, "schemas.txt")); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() of a failed upgrade without schemas.txt = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}
}

// A violation that the other files show fails the run beside the void.
func TestJudgeUpgradeUnreadBesideFail(t *testing.T) {
	t.Parallel()
	const relays, blocks, pods, aborted = "upgrade-relays-kept", "upgrade-blocks-kept", "upgrade-pods-running", "upgrade-aborted-kept"
	remade := func(c *Cluster) { c.Relays[0].UID = "made-again" }
	freed := func(c *Cluster) { c.Claims = c.Claims[1:] }
	twice := func(c *Cluster) {
		again := *c.Claims[0].DeepCopy()
		again.Name = "again"
		c.Claims = append(slices.Clone(c.Claims), again)
	}
	for _, tc := range []struct {
		file, kind string
		change     func(*Cluster)
	}{
		{"ledgers-before.json", relays, remade},
		{"ledgers-upgrade.json", relays, remade},
		{"resourceslices-before.json", blocks, freed},
		{"relayepochs-upgrade.json", blocks, freed},
		{"schemas.txt", blocks, freed},
		{"resourceclaims-before.json", blocks, func(c *Cluster) { c.Epochs = nil }},
		{"resourceclaims-before.json", blocks, twice},
		{"relays-before.json", pods, crash},
		{"schemas.txt", pods, crash},
		{"relayobjects-rollback.json", aborted, func(c *Cluster) { c.Objects[0].Status.PodUID = "9" }},
	} {
		u := upgraded(baseImages, headImages)
		c := u.After["upgrade"]
		c.Relays = slices.Clone(c.Relays)
		tc.change(&c)
		u.After["upgrade"] = c
		dir := writeUpgrade(t, u)
		if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
			t.Fatal(err)
		}
		obs, err := JudgeUpgrade(dir)
		i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == tc.kind })
		if err != nil || i < 0 || obs[i].Result != "fail" || !strings.Contains(fmt.Sprint(obs[i].Reasons), tc.file+": ") {
			t.Errorf("JudgeUpgrade() without %s = %+v, %v, want %s to fail and name the file", tc.file, obs, err, tc.kind)
		}
	}

	// The change came after the step whose file is missing.
	u := upgraded(baseImages, headImages)
	u.After["rollback"].Objects[0].Status.PodUID = "9"
	dir := writeUpgrade(t, u)
	if err := os.Remove(filepath.Join(dir, "relayobjects-upgrade.json")); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() of relay-2 with another Pod after the rollback, without relayobjects-upgrade.json = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}

	// The Relays after the upgrade show that the run got to it.
	u = upgraded(baseImages, headImages)
	for _, c := range append(slices.Collect(maps.Values(u.After)), u.Before) {
		c.Objects[0].Status.AbortedPodUIDs = nil
	}
	dir = writeUpgrade(t, u)
	if err := os.Remove(filepath.Join(dir, "marks.tsv")); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("JudgeUpgrade() of a relay-2 that was never aborted, without marks.tsv = %s %+v, %v, want FAIL", verdict(obs), obs, err)
	}

	succeeded := func(u *Upgrade) { u.Failed["rollback"] = "" }
	publishing := func(u *Upgrade) {
		c := u.After["rollback"]
		c.Slices = append(c.Slices, u.Before.Slices[1])
		u.After["rollback"] = c
	}
	for _, tc := range []struct {
		file   string
		change func(*Upgrade)
	}{
		{"relays-rollback.json", succeeded},
		{"digests-base.txt", succeeded},
		{"helm-rollback-rc.txt", publishing},
	} {
		u := rolledPast()
		tc.change(&u)
		dir := writeUpgrade(t, u)
		if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
			t.Fatal(err)
		}
		obs, err := JudgeUpgrade(dir)
		if o := obs[len(obs)-1]; err != nil || o.Kind != "upgrade-schema-refusal" || o.Result != "fail" || verdict(obs) != "FAIL" ||
			!strings.Contains(fmt.Sprint(o.Reasons), tc.file+": ") {
			t.Errorf("JudgeUpgrade() of a rollback past the schema without %s = %s %+v, %v, want FAIL with upgrade-schema-refusal naming the file", tc.file, verdict(obs), obs, err)
		}
	}
}

// crash makes c's voip-controller one that was started again.
func crash(c *Cluster) {
	i := slices.IndexFunc(c.Relays, func(p corev1.Pod) bool { return p.Labels["app.kubernetes.io/name"] == "voip-controller" })
	c.Relays[i].Status.ContainerStatuses = slices.Clone(c.Relays[i].Status.ContainerStatuses)
	c.Relays[i].Status.ContainerStatuses[0].RestartCount = 1
}

// gone is the content of a file that is not there.
const gone = "\x00"

// writeStop writes the files of upgrade.sh for a run that ended at relay-2
// with pods, and files in place of the usual ones, to the directory that it
// returns.
func writeStop(t *testing.T, pods []corev1.Pod, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	c := stepCluster(baseImages)
	c.Relays = append(slices.Clone(pods), systemPod("voip-controller", "vc-c", baseImages[1]))
	c.Objects[0].Spec.NodeNames = []string{"w2"}
	writeCluster(t, dir, "before", c)
	const up = `{"items":[{"metadata":{"name":"w2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
	usual := map[string]string{"stopped.txt": "voip-ns2/relay-2: no Pod relay-2.2\n", "nodes-before.json": up, "nodes-stopped.json": up,
		"digests-base.txt": "node\nvc\nrelay@sha256:b\n", "digests.txt": "node\nvc\nrelay\nrtpengine\n",
		"claim-relay-2.json": firstClaim, "node-before.log": baseLog(unprepared1, revoked1)}
	maps.Copy(usual, files)
	for name, s := range usual {
		file := filepath.Join(dir, name)
		if s == gone {
			_ = os.Remove(file)
		} else if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// judgeStop checks that the judge's verdict on writeStop's run is want, or
// an error if empty, with each of why in either, or not in it after a "!".
func judgeStop(t *testing.T, pods []corev1.Pod, files map[string]string, want string, why ...string) {
	t.Helper()
	obs, err := JudgeUpgrade(writeStop(t, pods, files))
	got := fmt.Sprint(obs, err)
	if (want == "") != (err != nil) || want != "" && (len(obs) == 0 || obs[len(obs)-1].Kind != "upgrade-setup" || verdict(obs) != want) {
		t.Errorf("JudgeUpgrade() with %q = %s, want %q ending with upgrade-setup", files, got, want)
	}
	for _, w := range why {
		if text, not := strings.CutPrefix(w, "!"); strings.Contains(got, text) == not {
			t.Errorf("JudgeUpgrade() with %q = %s, want %q", files, got, w)
		}
	}
}

func TestJudgeStopped(t *testing.T) {
	list := func(items ...any) string {
		b, err := json.Marshal(map[string]any{"kind": "List", "items": items})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	node := func(name string) corev1.Node {
		return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}}}
	}
	pod := func(name, uid string, sandbox corev1.ConditionStatus, state corev1.ContainerState) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns2", Name: name, UID: types.UID(uid)}, Spec: corev1.PodSpec{NodeName: "w2"},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodReadyToStartContainers, Status: sandbox}},
				ContainerStatuses: []corev1.ContainerStatus{{Name: "relay", Image: "relay@sha256:b", State: state}}}}
	}
	waiting := func(reason string) corev1.ContainerState {
		return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}
	}
	started := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, StartedAt: metav1.Unix(1, 0)}}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Unix(1, 0)}}
	unstarted := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "ContainerStatusUnknown"}}
	const yes, no = corev1.ConditionTrue, corev1.ConditionFalse

	// The Relay's status has UID 0 as aborted.
	refused, ready := pod("relay-2", "1", no, waiting("ContainerCreating")), pod("relay-2", "1", yes, waiting("ContainerCreating"))
	ended, aborted := pod("relay-2", "1", no, started), pod("relay-2", "0", yes, waiting("ContainerCreating"))
	installed, again := refused, pod("relay-2", "1", no, waiting("CrashLoopBackOff"))
	installed.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "install", State: started}}
	again.Status.ContainerStatuses[0].LastTerminationState = started
	unbound, elsewhere := refused, aborted
	unbound.Spec.NodeName, elsewhere.Namespace = "", "voip-ns1"
	rtpengine := pod("relay-2.2", "2", yes, waiting("ImagePullBackOff"))
	rtpengine.Status.ContainerStatuses[0].Image = "rtpengine"
	down, bothDown := list(node("w2")), list(node("w1"), node("w2"))
	const wasPrepared = "relay-2's first Pod was prepared"
	type files map[string]string
	for _, tc := range []struct {
		name  string
		pods  []corev1.Pod
		files files // in place of the usual ones
		want  string
		why   []string
	}{
		{name: "voip-controller made no Pod", want: "FAIL", why: []string{"neither relay-2 nor relay-2.2 is there"}},
		{name: "no Pod, the frozen node not Ready", files: files{"nodes-stopped.json": down}, want: "FAIL"},
		{name: "not aborted", pods: []corev1.Pod{refused}, want: "FAIL"},
		{name: "not aborted, a node not Ready", pods: []corev1.Pod{refused}, files: files{"nodes-before.json": down}, want: "INVALID"},
		{name: "not aborted, the frozen node not Ready", pods: []corev1.Pod{refused}, files: files{"nodes-stopped.json": down}, want: "FAIL"},
		{name: "not bound", pods: []corev1.Pod{unbound}, want: "FAIL"},
		{name: "not bound, the frozen node not Ready", pods: []corev1.Pod{unbound}, files: files{"nodes-stopped.json": down}, want: "INVALID",
			why: []string{"node w2 is not Ready"}},
		{name: "no Pod, another node not Ready too", files: files{"nodes-stopped.json": bothDown}, want: "INVALID",
			why: []string{"node w1 is not Ready", "!node w2"}},
		{name: "not unprepared, another node not Ready too", pods: []corev1.Pod{refused}, want: "INVALID", why: []string{"node w1 is not Ready", "!node w2"},
			files: files{"stopped.txt": "voip-ns2/relay-2: relay-2's claim was not unprepared\n", "nodes-stopped.json": bothDown}},
		{name: "a node not Ready, the Relay names none", pods: []corev1.Pod{refused}, want: "INVALID", why: []string{"node w2 is not Ready"},
			files: files{"relayobjects-before.json": list(v1alpha1.Relay{ObjectMeta: refused.ObjectMeta}), "nodes-stopped.json": down}},
		{name: "relay-2.2 crashes", pods: []corev1.Pod{pod("relay-2.2", "2", yes, waiting("CrashLoopBackOff"))}, want: "FAIL"},
		{name: "an image that was not loaded", pods: []corev1.Pod{pod("relay-2.2", "2", yes, waiting("ErrImagePull"))},
			files: files{"digests-base.txt": "node\nvc\nother\n"}, want: "FAIL"},
		{name: "kubelet lacks a loaded image", pods: []corev1.Pod{pod("relay-2.2", "2", yes, waiting("ImagePullBackOff"))}, want: "INVALID",
			why: []string{"ImagePullBackOff of the loaded image"}},
		{name: "kubelet lacks RTPengine's image", pods: []corev1.Pod{rtpengine}, want: "INVALID", why: []string{"of the loaded image rtpengine"}},
		{name: "no Relay made", files: files{"stopped.txt": "voip-ns1/relay-1: no Pod relay-1\n", "relayobjects-before.json": `{"items":[]}`},
			want: "INVALID", why: []string{"relay-1 was not made"}},
		{name: "the Relay not made", files: files{"stopped.txt": "voip-ns1/relay-9: no Pod relay-9\n"}, want: "INVALID", why: []string{"relay-9 was not made"}},
		{name: "Pods of other relays", pods: []corev1.Pod{elsewhere, pod("relay-2x", "3", no, waiting("ContainerCreating"))},
			files: files{"nodes-before.json": down}, want: "INVALID", why: []string{"neither relay-2 nor relay-2.2 is there"}},
		{name: "the Relays not read", pods: []corev1.Pod{refused}, files: files{"relayobjects-before.json": gone}, want: "INVALID",
			why: []string{"!was not made"}},
		{name: "stopped.txt cut in the Relay's name", files: files{"stopped.txt": "voip-ns2/rel"}, want: "INVALID", why: []string{"!was not made"}},

		{name: "aborted, no container started", pods: []corev1.Pod{pod("relay-2", "0", no, unstarted)},
			files: files{"nodes-before.json": down}, want: "INVALID"},
		{name: "prepared", pods: []corev1.Pod{ready}, want: "INVALID", why: []string{wasPrepared}},
		{name: "aborted and prepared", pods: []corev1.Pod{aborted}, want: "INVALID", why: []string{wasPrepared}},
		{name: "prepared and ended", pods: []corev1.Pod{ended}, want: "INVALID", why: []string{wasPrepared}},
		{name: "only the init container started", pods: []corev1.Pod{installed}, want: "INVALID", why: []string{wasPrepared}},
		{name: "a container runs", pods: []corev1.Pod{pod("relay-2", "1", no, running)}, want: "INVALID", why: []string{wasPrepared}},
		{name: "a container ran before", pods: []corev1.Pod{again}, want: "INVALID", why: []string{wasPrepared}},
		{name: "relay-2 not bound", files: files{"claim-relay-2.json": gone, "node-before.log": gone}, want: "FAIL", why: []string{"!upgrade-first-refused"}},
		{name: "no log of the base", pods: []corev1.Pod{refused}, files: files{"node-before.log": gone}, want: "FAIL", why: []string{"node-before.log: "}},

		{name: "files that are not judged", pods: []corev1.Pod{refused}, files: files{"leases-before.json": "{", "resourceclaims-before.json": gone}, want: "FAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			judgeStop(t, tc.pods, tc.files, tc.want, tc.why...)
		})
	}

	// Each file that cannot be read voids the run, unless the claim was
	// prepared after the Unprepare.
	accepted := baseLog(unprepared1, prepared1)
	for name, contents := range map[string][]string{"stopped.txt": {"", "voip-ns2/rel", "voip-ns2/relay-2: no Pod"},
		"relayobjects-before.json": {gone, "", `{"items":[`}, "nodes-before.json": {gone, "", `{"items":[`, `{"items":[]}`},
		"nodes-stopped.json": {gone, "", `{"items":[`, `{"items":[]}`}, "digests-base.txt": {gone, "", "node\nvc\n", "node\nvc\nrelay@sha2", "node vc relay\n"},
		"digests.txt": {gone, "", "node\nvc\nrelay\n", "node\nvc\nrelay\nrtp"}} {
		for _, content := range contents {
			t.Run(fmt.Sprintf("%s is %q", name, content), func(t *testing.T) {
				judgeStop(t, []corev1.Pod{refused}, files{name: content}, "INVALID", name)
				judgeStop(t, []corev1.Pod{ready}, files{name: content, "node-before.log": accepted}, "FAIL", name, "after its Unprepare")
			})
		}
	}
	for _, content := range []string{gone, "", `{"items":[`, `{"items":[]}`} {
		judgeStop(t, nil, files{"relays-before.json": content}, "", "relays-before.json", "!after its Unprepare")
		judgeStop(t, nil, files{"relays-before.json": content, "node-before.log": accepted}, "", "relays-before.json", "after its Unprepare")
	}
	// Without stopped.txt it is judged as a run with steps, which has none
	// unless marks.tsv has the first.
	relay := func(name string) string {
		return list(v1alpha1.Relay{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns2", Name: name}})
	}
	for _, tc := range []struct {
		name  string
		files files
		want  string
	}{
		{"aborted", files{}, "INVALID"},
		{"not aborted", files{"relayobjects-before.json": relay("relay-2")}, "INVALID"},
		{"no relay-2", files{"relayobjects-before.json": relay("relay-1"), "marks.tsv": ""}, "INVALID"},
		{"not aborted by the first step", files{"relayobjects-before.json": relay("relay-2"), "marks.tsv": "upgrade\t1000.0\n"}, "FAIL"},
	} {
		tc.files["stopped.txt"] = gone
		if obs, err := JudgeUpgrade(writeStop(t, []corev1.Pod{refused}, tc.files)); err != nil || len(obs) == 1 || verdict(obs) != tc.want {
			t.Errorf("JudgeUpgrade() without stopped.txt, %s = %s %+v, %v, want %s", tc.name, verdict(obs), obs, err, tc.want)
		}
	}
}

// A step that replaced Kamailio's Pod does not fail for the NG delete and
// Kamailio's log of its call, which have an observation of their own; any
// other step does.
func TestJudgeUpgradeKamailioReplaced(t *testing.T) {
	t.Parallel()
	const upgrade, second = "upgrade-media-upgrade", "upgrade-media-upgrade-2"
	ends := []runjson.SmokeCheck{{Name: "ng delete", Error: "no delete"}, {Name: "kamailio log", Error: "G2-NO-DELETE"}}
	for _, tc := range []struct {
		name   string
		pods   [4]string // Kamailio's before the steps and after each
		step   string    // whose call has smoke and lost packets
		smoke  []runjson.SmokeCheck
		lost   int
		unread string
		want   string
		by     string // the observation that decides
		ended  int    // the reasons of upgrade-kamailio-replaced
	}{
		{name: "replaced by each step", pods: [4]string{"k0", "k1", "k2", "k3"}, step: "upgrade", smoke: ends, want: "PASS", ended: 2},
		{name: "replaced, and both checks passed", pods: [4]string{"k0", "k1", "k1", "k1"}, step: "upgrade",
			smoke: []runjson.SmokeCheck{{Name: "ng delete", OK: true}, {Name: "kamailio log", OK: true}}, want: "PASS", ended: 2},
		{name: "kept", pods: [4]string{"k0", "k0", "k0", "k0"}, step: "upgrade", smoke: ends, want: "FAIL", by: upgrade},
		{name: "kept by the last step alone", pods: [4]string{"k0", "k1", "k2", "k2"}, step: "upgrade-2", smoke: ends, want: "FAIL", by: second},
		{name: "no Kamailio, as on kind", step: "upgrade", smoke: ends[:1], want: "FAIL", by: upgrade},
		{name: "no Kamailio after the step", pods: [4]string{"k0", "", "k1", "k1"}, step: "upgrade", smoke: ends, want: "FAIL", by: upgrade},
		{name: "replaced, and packets lost", pods: [4]string{"k0", "k1", "k1", "k1"}, step: "upgrade", smoke: ends, lost: 3, want: "FAIL", by: upgrade, ended: 2},
		{name: "replaced, and no tone", pods: [4]string{"k0", "k1", "k1", "k1"}, step: "upgrade", smoke: append(ends[:2:2], runjson.SmokeCheck{Name: "tone"}),
			want: "FAIL", by: upgrade, ended: 2},
		{name: "Pods not read", pods: [4]string{"k0", "k1", "k1", "k1"}, step: "upgrade", smoke: ends, unread: "relays-upgrade.json", want: "INVALID", by: upgrade},
		{name: "Pods not read, and packets lost", pods: [4]string{"k0", "k1", "k1", "k1"}, step: "upgrade", smoke: ends, lost: 3, unread: "relays-upgrade.json",
			want: "FAIL", by: upgrade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := upgraded(baseImages, headImages)
			kamailio := func(c Cluster, uid string) Cluster {
				if uid != "" {
					p := systemPod("kamailio", "kamailio-"+uid, "kamailio")
					p.Namespace, p.UID = "kamailio", types.UID(uid)
					c.Relays = append(slices.Clone(c.Relays), p)
				}
				return c
			}
			u.Before = kamailio(u.Before, tc.pods[0])
			for i, s := range upgradeSteps {
				u.After[s.name] = kamailio(u.After[s.name], tc.pods[i+1])
			}
			c := u.Calls[tc.step]
			c.Smoke = append(c.Smoke, tc.smoke...)
			c.Directions[0].Loss.EndToEnd.Lost = tc.lost
			u.Calls[tc.step] = c
			dir := writeUpgrade(t, u)
			if tc.unread != "" {
				writeFile(t, filepath.Join(dir, tc.unread), "")
			}
			obs, err := JudgeUpgrade(dir)
			if err != nil || verdict(obs) != tc.want {
				t.Errorf("JudgeUpgrade() = %s %+v, %v, want %s", verdict(obs), obs, err, tc.want)
			}
			ended := 0
			for _, o := range obs {
				if o.Kind == upgradeEnded {
					ended = len(o.Reasons)
					if o.Result != "holds" || !strings.Contains(string(o.Reasons[0]), `"ng delete"`) || !strings.HasSuffix(string(o.Reasons[0]), "(#5944)") {
						t.Errorf("%s = %s %q", o.Kind, o.Result, o.Reasons)
					}
				}
				if o.Kind == tc.by && o.Result == "holds" {
					t.Errorf("%s holds, want it to decide", tc.by)
				}
			}
			if ended != tc.ended {
				t.Errorf("%s has %d reasons, want %d", upgradeEnded, ended, tc.ended)
			}
		})
	}
}
