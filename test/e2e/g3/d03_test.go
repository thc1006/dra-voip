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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// slice is a version of the worker's slice with block b in state, ""
// for no taint.
func slice(rv, state string) resourceapi.ResourceSlice {
	d := resourceapi.Device{Name: "b"}
	if state != "" {
		d.Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: state, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
	}
	return resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{ResourceVersion: rv}, Spec: resourceapi.ResourceSliceSpec{Devices: []resourceapi.Device{d}}}
}

func pod(name, rv, node string, deleted bool) corev1.Pod {
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, ResourceVersion: rv}, Spec: corev1.PodSpec{NodeName: node}}
	if deleted {
		// A zero time does not survive JSON.
		p.DeletionTimestamp = &metav1.Time{Time: time.Unix(1, 0)}
	}
	return p
}

func ready(p corev1.Pod) corev1.Pod {
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	return p
}

// node is a version of the worker w, Ready or not, with image i on it.
func node(rv string, ready corev1.ConditionStatus) corev1.Node {
	return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w", ResourceVersion: rv}, Status: corev1.NodeStatus{
		Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}, Images: []corev1.ContainerImage{{Names: []string{"i"}}}}}
}

// crashed is a run in which relay-1 held the block through two kills,
// was Ready at resourceVersion 45 and deleted at 50, and relay-2 got the
// block after Cooling and was Ready.
func crashed() Crashed {
	c := Crashed{
		Variant: "reconcile-row5-files",
		Points:  []string{"prepare/after-cas", "reconcile/row5-files"},
		Hits:    []string{"prepare/after-cas kill", "reconcile/row5-files kill"},
		Early:   []string{"prepare/after-cas kill", "reconcile/row5-files kill"},
		Ends:    Ends{Restarts: 2, Ended: 2},
		Slices: []resourceapi.ResourceSlice{slice("10", ""), slice("20", "Starting"), slice("40", "Starting"),
			slice("60", "Cleaning"), slice("70", "Cooling"), slice("80", ""), slice("90", "Starting")},
		Pods: []corev1.Pod{pod("relay-1", "15", "w", false), pod("relay-2", "16", "", false), ready(pod("relay-1", "45", "w", false)),
			pod("relay-1", "50", "w", true), ready(pod("relay-2", "85", "w", false))},
		Nodes: []corev1.Node{node("5", corev1.ConditionTrue), node("30", corev1.ConditionTrue), node("95", corev1.ConditionFalse)},
		Whole: true,
	}
	for i := range c.Pods {
		c.Pods[i].Spec.Containers = []corev1.Container{{Name: "relay", Image: "i"}}
	}
	return c
}

// stuck is crashed with a relay-1 that never got Ready.
func stuck() Crashed {
	c := crashed()
	c.Pods[2].Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}, {Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	return c
}

// died is c with a relay-1 that ends in phase for reason at 50 and stays
// until the driver deletes it at 95. relay-2 gets the block in between.
func died(c Crashed, phase corev1.PodPhase, reason string) Crashed {
	c.Pods[3].DeletionTimestamp = nil
	c.Pods[3].Status = corev1.PodStatus{Phase: phase, Reason: reason}
	last := pod("relay-1", "95", "w", true)
	last.Status = c.Pods[3].Status
	c.Pods = append(c.Pods, last)
	return c
}

func evicted() Crashed { return died(stuck(), corev1.PodFailed, "Evicted") }

// diedAlone is crashed with a relay-1 that Failed for reason, and a relay-2
// on no node until after the delete.
func diedAlone(reason string) Crashed {
	c := died(crashed(), corev1.PodFailed, reason)
	c.Pods[4].Spec.NodeName = ""
	c.Pods = append(c.Pods, ready(pod("relay-2", "97", "w", false)))
	return c
}

func TestKills(t *testing.T) {
	tests := []struct {
		name   string
		run    func() Crashed
		change func(*Crashed)
		want   runjson.JudgmentResult
	}{
		{"all hit", crashed, func(*Crashed) {}, "holds"},
		{"a point not hit", crashed, func(c *Crashed) { c.Hits, c.Ends = c.Hits[:1], Ends{Restarts: 1, Ended: 1} }, "void"},
		{"fewer restarts than kills", crashed, func(c *Crashed) { c.Restarts = 1 }, "void"},
		{"ended once more by SIGKILL", crashed, func(c *Crashed) { c.Ends = Ends{Restarts: 3, Ended: 3} }, "void"},
		{"ended once more by itself", crashed, func(c *Crashed) { c.Ends = Ends{Restarts: 3, Ended: 3, Other: "Error, exit code 2"} }, "fail"},
		{"ended as often as killed, the last time by itself", crashed, func(c *Crashed) { c.Other = "Error, exit code 2" }, "fail"},
		{"ended by itself, not restarted", crashed, func(c *Crashed) { c.Ends = Ends{Restarts: 2, Ended: 3, Other: "Error, exit code 2"} }, "fail"},
		{"not counted", crashed, func(c *Crashed) { c.Uncounted = true }, "void"},
		{"not counted, ended by itself", crashed, func(c *Crashed) { c.Uncounted, c.Other = true, "Error, exit code 2" }, "fail"},
		{"no point", crashed, func(c *Crashed) { c.Points, c.Hits, c.Ends = nil, nil, Ends{} }, "void"},
		{"one of its two points", crashed, func(c *Crashed) { c.Points, c.Hits, c.Ends = c.Points[:1], c.Hits[:1], Ends{Restarts: 1, Ended: 1} }, "void"},
		{"one of its two points, ended by itself", crashed, func(c *Crashed) { c.Points, c.Other = c.Points[:1], "Error, exit code 2" }, "fail"},
		{"another variant's points", crashed, func(c *Crashed) { c.Variant = "prepare" }, "void"},
		{"no variant of D03", crashed, func(c *Crashed) { c.Variant = "other" }, "void"},
		{"no variant of D03 and no point", crashed, func(c *Crashed) { c.Variant, c.Points, c.Hits, c.Ends = "other", nil, nil, Ends{} }, "void"},
		{"relay-1 never Ready", stuck, func(*Crashed) {}, "holds"},
		{"relay-1 never Ready after the first point", stuck, func(c *Crashed) { c.Hits, c.Early, c.Ends = c.Hits[:1], c.Early[:1], Ends{Restarts: 1, Ended: 1} }, "holds"},
		{"relay-1 never Ready, no point hit", stuck, func(c *Crashed) { c.Hits, c.Early, c.Ends = nil, nil, Ends{} }, "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.run()
			tt.change(&c)
			if got := Kills(c); got.Result != tt.want {
				t.Errorf("Kills() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// A fault-hits.log that is empty or cut does not hide an end of
// dra-voip-node's own.
func TestD03KillsUncounted(t *testing.T) {
	const own = `{"items": [{"status": {"containerStatuses": [{"restartCount": 5, "state": {"running": {}}, "lastState": {"terminated": {"reason": "Error", "exitCode": 2}}}]}}]}`
	for _, hits := range []string{"", "prepare/after-cas ki"} {
		dir := writeD03(t, crashed())
		keptFiles(t, dir, map[string]string{"node-pods.json": own, "fault-hits.log": hits})
		obs, err := D03(dir)
		if err != nil {
			t.Fatal(err)
		}
		why := fmt.Sprint(obs[1].Reasons)
		if obs[1].Result != "fail" || !strings.Contains(why, "ended 5 times, the last time with Error, exit code 2") || !strings.Contains(why, "the kills could not be counted") {
			t.Errorf("with fault-hits.log %q %s = %s %s", hits, obs[1].Kind, obs[1].Result, why)
		}
	}
}

// An end that waits for its restart counts, and a SIGKILL is no end of
// dra-voip-node's own unless the kernel sent it for want of memory.
func TestEnds(t *testing.T) {
	const running, killed = `"state": {"running": {}}`, `{"terminated": {"reason": "Error", "exitCode": 137}}`
	for _, tt := range []struct {
		name, status string
		want         Ends
	}{
		{"never ended", `"restartCount": 0, ` + running, Ends{}},
		{"killed", `"restartCount": 2, "lastState": ` + killed + `, ` + running, Ends{Restarts: 2, Ended: 2}},
		{"killed, waits for its restart", `"restartCount": 1, "lastState": ` + killed + `, "state": {"waiting": {}}`, Ends{Restarts: 1, Ended: 2}},
		{"ended by itself", `"restartCount": 3, "lastState": {"terminated": {"reason": "Error", "exitCode": 2}}, ` + running, Ends{3, 3, "Error, exit code 2"}},
		{"ended by itself after a kill", `"restartCount": 2, "lastState": ` + killed + `, "state": {"terminated": {"reason": "Error", "exitCode": 1}}`, Ends{2, 3, "Error, exit code 1"}},
		{"out of memory", `"restartCount": 3, "lastState": {"terminated": {"reason": "OOMKilled", "exitCode": 137}}, ` + running, Ends{3, 3, "OOMKilled, exit code 137"}},
	} {
		var p corev1.Pod
		if err := json.Unmarshal([]byte(`{"status": {"containerStatuses": [{`+tt.status+`}]}}`), &p); err != nil {
			t.Fatal(err)
		}
		var got Ends
		if got.add(p); got != tt.want {
			t.Errorf("%s: ends = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestD03Precondition(t *testing.T) {
	c := crashed()
	if got := D03Precondition(c); got.Result != "holds" {
		t.Errorf("D03Precondition() of one block = %s %q, want holds", got.Result, got.Reasons)
	}
	c.Slices[3].Spec.Devices = append(c.Slices[3].Spec.Devices, slice("60", "").Spec.Devices...)
	if got := D03Precondition(c); got.Result != "void" {
		t.Errorf("D03Precondition() of two blocks = %s, want void", got.Result)
	}
}

// kindImages gives relay-1 the image names of a run on kind. The worker
// lists them, voip-relay's only in its first n versions.
func kindImages(c *Crashed, n int) {
	const rtpengine = "localhost:38075/dra-voip/rtpengine@sha256:932879ba99a13507702d0addf6127427f8f65ca383d3a98e614b8ba460ed0608"
	const voipRelay = "localhost:38075/dra-voip/voip-relay@sha256:e93796eb529e312bc524cea72e934afc2f920d3c8f189f0872b50bc12898cd21"
	c.Pods[0].Spec.InitContainers, c.Pods[0].Spec.Containers = []corev1.Container{{Image: voipRelay}}, []corev1.Container{{Image: rtpengine}}
	for i := range c.Nodes {
		c.Nodes[i].Status.Images = []corev1.ContainerImage{{Names: []string{rtpengine}}, {Names: []string{"registry.k8s.io/pause:3.10"}}}
		if i < n {
			c.Nodes[i].Status.Images = append(c.Nodes[i].Status.Images, corev1.ContainerImage{Names: []string{voipRelay}})
		}
	}
}

// waits is the status of a Pod whose container relay waits.
func waits(reason, message string) corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
		{Name: "relay", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: message}}}}}
}

// hit makes point the only one, hit once before relay-1's end.
func hit(point string) func(*Crashed) {
	return func(c *Crashed) {
		c.Points, c.Hits, c.Early, c.Restarts = []string{point}, []string{point + " kill"}, []string{point + " kill"}, 1
	}
}

// Without one piece of its evidence a relay-1 that was never Ready voids
// d03-relay-ready, with the piece named.
func TestRelayReady(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Crashed)
		want   runjson.JudgmentResult
		reason string
	}{
		{"never Ready", func(*Crashed) {}, "fail", "a kill of dra-voip-node hit its start"},
		{"only the first point hit", func(c *Crashed) { c.Early = c.Early[:1] }, "fail", "a kill of dra-voip-node hit its start"},
		{"Ready only as the next Pod of its name", func(c *Crashed) { c.Pods = append(c.Pods, ready(pod("relay-1", "90", "w", false))) }, "fail", "no watched version of relay-1 was Ready"},
		{"never placed, relay-2 killed", func(c *Crashed) {
			c.Pods = []corev1.Pod{pod("relay-1", "15", "", false), pod("relay-2", "20", "w", false), pod("relay-1", "50", "", true)}
		}, "void", "relay-1 was on no node before its end"},
		{"relay-2 placed too", func(c *Crashed) { c.Pods[1].Spec.NodeName = "w" }, "void", "relay-2 was on a node before relay-1 was deleted"},
		{"relay-1 Failed, relay-2 placed and killed", func(c *Crashed) { *c = evicted(); c.Pods[3].Status.Reason = "" }, "void", "relay-2 was on a node before relay-1 was deleted"},
		{"relay-1 Failed, not deleted", func(c *Crashed) { *c = evicted(); c.Pods, c.Pods[3].Status.Reason = c.Pods[:4], "" }, "void", "relay-1 was not seen deleted"},
		{"hit only after its end", func(c *Crashed) { c.Early = nil }, "void", "no fault point of prepare, files, authorize or confirm was hit before relay-1 was deleted"},
		{"a files point hit", hit("files/after-rename"), "fail", "a kill of dra-voip-node hit its start"},
		{"an authorize point hit", hit("authorize/after-cas"), "fail", "a kill of dra-voip-node hit its start"},
		{"a confirm point hit", hit("confirm/before-write"), "fail", "a kill of dra-voip-node hit its start"},
		{"only a sync hit", hit("sync/after-cas"), "void", "no fault point of prepare, files, authorize or confirm was hit before relay-1 was deleted"},
		{"only a heartbeat hit", hit("heartbeat/after-cas"), "void", "no fault point of prepare, files, authorize or confirm was hit before relay-1 was deleted"},
		{"not deleted", func(c *Crashed) { c.Pods = c.Pods[:3] }, "void", "relay-1 was not seen deleted"},
		{"fewer restarts than kills", func(c *Crashed) { c.Restarts = 1 }, "void", "dra-voip-node restarted 1 times for 2 kills"},
		{"watch cut", func(c *Crashed) { c.Whole = false }, "void", "a watch did not run throughout"},
		{"worker not Ready", func(c *Crashed) { c.Nodes[1] = node("30", corev1.ConditionFalse) }, "void", "node w was not Ready at resourceVersion 30"},
		{"worker watched late", func(c *Crashed) { c.Nodes = c.Nodes[1:] }, "void", "node w was not watched from before relay-1 was placed"},
		{"image not on the worker", func(c *Crashed) { c.Pods[0].Spec.InitContainers = []corev1.Container{{Image: "j"}} }, "void", "image j was not seen on node w"},
		{"image on the worker only after relay-1", func(c *Crashed) {
			c.Pods[0].Spec.Containers[0].Image, c.Nodes[1].Status.Images = "j", []corev1.ContainerImage{{Names: []string{"j"}}}
		}, "void", "image j was not seen on node w before relay-1 was placed"},
		{"image gone from the worker before relay-1", func(c *Crashed) {
			c.Nodes = append([]corev1.Node{node("3", corev1.ConditionTrue)}, c.Nodes...)
			c.Pods[0].Spec.Containers[0].Image, c.Nodes[0].Status.Images = "j", []corev1.ContainerImage{{Names: []string{"j"}}}
		}, "void", "image j was not seen on node w before relay-1 was placed"},
		{"images as kind names them", func(c *Crashed) { kindImages(c, len(c.Nodes)) }, "fail", "a kill of dra-voip-node hit its start"},
		{"images on kind, voip-relay's not listed", func(c *Crashed) { kindImages(c, 0) }, "void", "image localhost:38075/dra-voip/voip-relay@sha256:e93796eb"},
		{"waits for its claim", func(c *Crashed) { c.Pods[3].Status = waits("ContainerCreating", "") }, "fail",
			"no watched version of relay-1 was Ready; it ended Pending, relay waits: ContainerCreating, and a kill of dra-voip-node hit its start"},
		{"its image cannot be pulled", func(c *Crashed) { c.Pods[3].Status = waits("ImagePullBackOff", "dial tcp: i/o timeout") }, "void", "relay waits: ImagePullBackOff dial tcp: i/o timeout"},
		{"an init container's image cannot be pulled", func(c *Crashed) {
			st := waits("ErrImagePull", "not found")
			c.Pods[3].Status = corev1.PodStatus{Phase: st.Phase, InitContainerStatuses: st.ContainerStatuses}
		}, "void", "relay waits: ErrImagePull not found"},
		{"out of memory", func(c *Crashed) {
			c.Pods[3].Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "relay",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}}}
		}, "fail", "it ended Failed, relay ended: OOMKilled, exit code 137, and a kill of dra-voip-node hit its start"},
		{"evicted", func(c *Crashed) {
			c.Pods[3].Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "low on resource: ephemeral-storage"}
		}, "void", "it ended Failed Evicted low on resource: ephemeral-storage"},
		{"Ready, Failed before its delete", func(c *Crashed) { *c = died(crashed(), corev1.PodFailed, "") }, "void", "relay-1 was Ready, but ended before it was deleted; it ended Failed"},
		{"Ready, evicted before its delete", func(c *Crashed) { *c = died(crashed(), corev1.PodFailed, "Evicted") }, "void", "relay-1 was Ready, but ended before it was deleted; it ended Failed Evicted"},
		{"Ready, Succeeded before its delete", func(c *Crashed) { *c = died(crashed(), corev1.PodSucceeded, "") }, "void", "relay-1 was Ready, but ended before it was deleted; it ended Succeeded"},
		{"Ready, Failed after its delete", func(c *Crashed) {
			*c = crashed()
			last := pod("relay-1", "55", "w", true)
			last.Status.Phase = corev1.PodFailed
			c.Pods = append(c.Pods, last)
		}, "holds", ""},
		{"a file missing", func(c *Crashed) { c.Unread = []string{"no node-watch.json"} }, "void", "no node-watch.json"},
		{"Failed as its node shut down", func(c *Crashed) { c.Pods[3].Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Terminated"} }, "void", "relay-1 Failed as a Pod: Terminated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := stuck()
			tt.change(&c)
			got := RelayReady(c)
			if got.Result != tt.want || !strings.Contains(fmt.Sprint(got.Reasons), tt.reason) {
				t.Errorf("RelayReady() = %s %q, want %s with %q", got.Result, got.Reasons, tt.want, tt.reason)
			}
		})
	}
	if got := RelayReady(crashed()); got.Result != "holds" {
		t.Errorf("RelayReady() of a Ready relay-1 = %s %q, want holds", got.Result, got.Reasons)
	}
}

// A relay-1 that was Ready and ended before its delete fails
// d03-relay-ready when relay-2 waited until then, and voids it without one
// piece of the evidence, with the piece named.
func TestRelayDied(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*Crashed)
		want   runjson.JudgmentResult
		reason string
	}{
		{"Failed", func(*Crashed) {}, "fail", "relay-1 was Ready, but ended before it was deleted; it ended Failed, and a kill of dra-voip-node hit its start"},
		{"Succeeded", func(c *Crashed) { c.Pods[3].Status.Phase = corev1.PodSucceeded }, "fail", "it ended Succeeded, and a kill"},
		{"only the first point hit", func(c *Crashed) { c.Early = c.Early[:1] }, "fail", "a kill of dra-voip-node hit its start"},
		{"evicted", func(c *Crashed) { c.Pods[3].Status.Reason = "Evicted" }, "void", "relay-1 Failed as a Pod: Evicted"},
		{"Failed as its node shut down", func(c *Crashed) { c.Pods[3].Status.Reason = "Terminated" }, "void", "relay-1 Failed as a Pod: Terminated"},
		{"relay-2 placed before the delete", func(c *Crashed) { c.Pods[4].Spec.NodeName = "w" }, "void", "relay-2 was on a node before relay-1 was deleted"},
		{"not deleted", func(c *Crashed) { c.Pods = c.Pods[:5] }, "void", "relay-1 was not seen deleted"},
		{"no point hit before the delete", func(c *Crashed) { c.Early = nil }, "void", "no fault point of prepare, files, authorize or confirm was hit"},
		{"only a sync hit", hit("sync/after-cas"), "void", "no fault point of prepare, files, authorize or confirm was hit"},
		{"fewer restarts than kills", func(c *Crashed) { c.Restarts = 1 }, "void", "dra-voip-node restarted 1 times for 2 kills"},
		{"watch cut", func(c *Crashed) { c.Whole = false }, "void", "a watch did not run throughout"},
		{"worker not Ready", func(c *Crashed) { c.Nodes[1] = node("30", corev1.ConditionFalse) }, "void", "node w was not Ready at resourceVersion 30"},
		{"worker watched late", func(c *Crashed) { c.Nodes = c.Nodes[1:] }, "void", "node w was not watched from before relay-1 was placed"},
		{"image not on the worker", func(c *Crashed) { c.Pods[0].Spec.Containers[0].Image = "j" }, "void", "image j was not seen on node w"},
		{"a file missing", func(c *Crashed) { c.Unread = []string{"no node-watch.json"} }, "void", "no node-watch.json"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := diedAlone("")
			tt.change(&c)
			got := RelayReady(c)
			if got.Result != tt.want || !strings.Contains(fmt.Sprint(got.Reasons), tt.reason) {
				t.Errorf("RelayReady() = %s %q, want %s with %q", got.Result, got.Reasons, tt.want, tt.reason)
			}
		})
	}
}

// begun is p with its sandbox started, which follows its Prepare.
func begun(p corev1.Pod) corev1.Pod {
	p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue})
	return p
}

// blockRun is a run with the versions of the block in s, as in "10:free
// 20:Starting". relay-1 is as in crashed, or was evicted, never Ready or on
// no node, as how says. relay-2 is on the worker from placed on and its
// sandbox runs from given on, never for 0.
func blockRun(how string, placed, given int, s string) Crashed {
	c := crashed()
	if strings.Contains(how, "never Ready") {
		c = stuck()
	}
	if strings.Contains(how, "evicted") {
		c = died(c, corev1.PodFailed, "Evicted")
	}
	c.Pods = slices.DeleteFunc(c.Pods, func(p corev1.Pod) bool { return p.Name == "relay-2" })
	if placed > 0 {
		c.Pods = append(c.Pods, pod("relay-2", strconv.Itoa(placed), "w", false))
	}
	if given > 0 {
		c.Pods = append(c.Pods, begun(pod("relay-2", strconv.Itoa(given), "w", false)))
	}
	if strings.Contains(how, "on no node") {
		for i := range c.Pods {
			if c.Pods[i].Name == "relay-1" {
				c.Pods[i].Spec.NodeName = ""
			}
		}
	}
	slices.SortFunc(c.Pods, func(a, b corev1.Pod) int { return cmp.Compare(rv(a.ResourceVersion), rv(b.ResourceVersion)) })
	c.Slices = nil
	for v := range strings.FieldsSeq(s) {
		at, state, _ := strings.Cut(v, ":")
		c.Slices = append(c.Slices, slice(at, strings.TrimPrefix(state, "free")))
	}
	return c
}

// relay-1 is on the worker at 15, Ready at 45 and at its end at 50.
func TestNotFreed(t *testing.T) {
	for _, tt := range []struct {
		name, relay1  string
		placed, given int // relay-2
		block         string
		want          runjson.JudgmentResult
	}{
		{"through Cooling", "deleted", 85, 91, "10:free 20:Starting 55:Draining 60:Cleaning 70:Cooling 80:free 90:Starting", "holds"},
		{"through Cooling before the delete", "evicted, never Ready", 85, 91, "10:free 20:Starting 60:Cleaning 70:Cooling 80:free 90:Starting", "holds"},
		{"stays Quarantined", "deleted", 0, 0, "20:Starting 30:Quarantined 60:Quarantined", "holds"},
		{"freed while held", "deleted", 0, 0, "10:free 20:Starting 30:free 40:Starting", "fail"},
		{"freed before the eviction", "evicted, never Ready", 0, 0, "10:free 20:Starting 30:free 40:Starting", "fail"},
		{"freed without Cooling", "deleted", 85, 91, "20:Starting 60:free 90:Starting", "fail"},
		{"Cooling only before the delete", "deleted", 85, 91, "20:Starting 40:Cooling 60:free 90:Starting", "fail"},
		{"Cooling already at the eviction", "evicted, never Ready", 85, 0, "20:Starting 48:Cleaning 49:Cooling 80:free", "void"},
		{"Cooling already at the eviction, then relay-2's", "evicted", 85, 91, "20:Starting 49:Cooling 90:Starting", "void"},
		{"Cooling already at the eviction, then freed after Cleaning", "evicted", 0, 0, "20:Starting 49:Cooling 80:free 90:Starting 95:Cleaning 100:free", "fail"},
		{"Cooling, held again", "evicted, never Ready", 85, 0, "20:Cooling 40:Starting 80:free", "fail"},
		{"held, relay-2's at once", "deleted", 85, 91, "20:Starting", "fail"},
		{"freed after Cooling and Quarantined", "deleted", 0, 0, "10:free 20:Starting 55:Cooling 60:Quarantined 80:free", "fail"},
		{"relay-2's, then freed without Cooling", "deleted", 85, 91, "10:free 20:Starting 60:Cleaning 70:Cooling 80:free 90:Starting 100:free", "fail"},

		{"late taint", "evicted", 85, 91, "10:free 55:Cleaning 70:Cooling 80:free 90:Starting", "fail"},
		{"late Quarantined", "evicted", 0, 0, "10:free 55:Quarantined", "fail"},
		{"late Cooling", "evicted", 85, 91, "10:free 55:Cooling 80:free 90:Starting", "fail"},
		{"late taint of relay-1's use", "evicted", 85, 91, "10:free 55:Serving 60:Cleaning 70:Cooling 80:free 90:Starting", "fail"},
		{"late taint, relay-2 waits on the worker", "evicted", 52, 91, "10:free 55:Cleaning 70:Cooling 80:free 90:Starting", "fail"},
		{"late taint of relay-1's use, relay-2 waits on the worker", "evicted", 52, 91, "10:free 55:Serving 60:Cleaning 70:Cooling 80:free 90:Starting", "fail"},
		{"late Cleaning, then nothing", "evicted", 0, 0, "10:free 55:Cleaning", "fail"},

		{"relay-2's at once", "evicted", 85, 91, "10:free 90:Starting", "fail"},
		{"relay-2's at once, then Cooling", "evicted", 85, 91, "10:free 90:Starting 100:Cooling", "fail"},
		{"relay-2's at once, then Quarantined", "evicted", 85, 91, "10:free 90:Prepared 100:Quarantined", "fail"},
		{"relay-2's after Cleaning", "evicted", 52, 91, "10:free 55:Cleaning 90:Starting 100:Cooling", "fail"},
		{"relay-2's after Quarantined", "evicted", 52, 91, "10:free 55:Quarantined 90:Starting 100:Quarantined", "fail"},
		{"relay-2's after Quarantined, its sandbox not seen", "deleted", 85, 0, "10:free 20:Starting 55:Quarantined 90:Prepared", "fail"},
		{"freed after a late Cleaning, then Cooling", "evicted", 0, 0, "10:free 55:Cleaning 60:free 70:Cooling", "fail"},
		{"freed after a late Quarantined", "evicted", 0, 0, "10:free 55:Quarantined 80:free", "fail"},
		{"freed after a late Cooling and Quarantined", "evicted", 0, 0, "10:free 55:Cooling 60:Quarantined 80:free", "fail"},

		{"late taint after the delete", "deleted", 0, 0, "10:free 55:Cleaning 70:Cooling 80:free", "fail"},
		{"late Quarantined after the delete", "deleted", 0, 0, "10:free 55:Quarantined", "fail"},
		{"never tainted", "deleted", 0, 0, "10:free 80:free", "fail"},
		{"never tainted, evicted", "evicted", 0, 0, "10:free 80:free", "fail"},

		{"never used by relay-1", "deleted, never Ready", 85, 91, "10:free 90:Starting", "holds"},
		{"never used by an evicted relay-1", "evicted, never Ready", 52, 91, "10:free 90:Starting", "holds"},
		{"relay-2's from before the delete", "deleted, never Ready, on no node", 25, 31, "10:free 30:Starting 60:Serving", "holds"},
		{"only relay-2's, then freed", "deleted, never Ready", 85, 91, "10:free 90:Starting 100:free", "fail"},
		{"relay-2's after a late Cleaning", "evicted, never Ready", 52, 91, "10:free 55:Cleaning 90:Starting", "fail"},

		{"Frozen before relay-1's use", "deleted", 85, 91, "10:free 12:Frozen 14:free 20:Starting 60:Cleaning 70:Cooling 80:free 90:Starting", "holds"},
		{"only Frozen before relay-2's use", "deleted, never Ready", 85, 91, "10:free 30:Frozen 40:free 90:Starting", "holds"},
		{"Frozen after Cooling", "deleted", 85, 91, "10:free 20:Starting 60:Cleaning 70:Cooling 75:Frozen 80:free 90:Starting", "holds"},
		{"Frozen after Cleaning", "deleted", 0, 0, "10:free 20:Starting 60:Cleaning 75:Frozen", "fail"},
		{"only Frozen before the delete", "deleted", 0, 0, "10:free 20:Frozen", "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := NotFreed(blockRun(tt.relay1, tt.placed, tt.given, tt.block)); got.Result != tt.want {
				t.Errorf("NotFreed() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// A watch that stopped fails only what the versions it saw break.
func TestNotFreedCut(t *testing.T) {
	for _, tt := range []struct {
		name, block string
		pods        int // of relay-1's at 15, 45 and 50 and relay-2's at 85 and 91
		want        runjson.JudgmentResult
	}{
		{"nothing broken", "10:free 20:Starting 60:Cleaning 70:Cooling", 5, "void"},
		{"freed while held", "10:free 20:Starting 30:free", 5, "fail"},
		{"freed while held, relay-1's end not seen", "10:free 20:Starting 30:free", 2, "fail"},
		{"freed after Cooling, relay-1's end not seen", "10:free 20:Starting 60:Cleaning 70:Cooling 80:free", 2, "void"},
		{"freed after Cleaning, relay-1's end not seen", "10:free 20:Starting 60:Cleaning 80:free", 2, "fail"},
		{"relay-2's, the slices before that not seen", "10:free 20:Starting", 5, "void"},
		{"relay-2's at once", "10:free 20:Starting 95:Serving", 5, "fail"},
		{"no taint seen yet", "10:free", 5, "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := blockRun("deleted", 85, 91, tt.block)
			c.Pods, c.Whole = c.Pods[:tt.pods], false
			if got := NotFreed(c); got.Result != tt.want {
				t.Errorf("NotFreed() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// waiting is crashed with a relay-2 that got the block and was not Ready.
func waiting() Crashed {
	c := crashed()
	c.Pods[4], c.Nodes = pod("relay-2", "85", "w", false), c.Nodes[:2]
	return c
}

// Without one piece of its evidence a relay-2 that is not Ready voids
// d03-next-ready, with the piece named.
func TestNextReady(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*Crashed)
		want   runjson.JudgmentResult
		reason string
	}{
		{"Ready", func(c *Crashed) { *c = crashed() }, "holds", ""},
		{"Ready, relay-1 evicted", func(c *Crashed) { *c = evicted() }, "holds", ""},
		{"Ready, watch cut", func(c *Crashed) { *c = crashed(); c.Whole = false }, "void", "a watch did not run throughout"},
		{"not Ready on the block", func(*Crashed) {}, "fail", "relay-2 was not Ready at the end of the run"},
		{"Ready only for a while", func(c *Crashed) { c.Pods = append(c.Pods[:4], ready(c.Pods[4]), pod("relay-2", "92", "w", false)) }, "fail", "relay-2 was not Ready"},
		{"on no node, the block free", func(c *Crashed) { c.Pods, c.Slices = c.Pods[:4], c.Slices[:6] }, "fail", "relay-2 was not Ready"},
		{"on no node, the block never used", func(c *Crashed) { c.Pods, c.Slices = c.Pods[:4], c.Slices[:1] }, "fail", "relay-2 was not Ready"},
		{"on no node, the block Starting", func(c *Crashed) { c.Pods, c.Slices = c.Pods[:4], c.Slices[:3] }, "fail", "relay-2 was not Ready"},
		{"on no node, the block Cleaning", func(c *Crashed) { c.Pods, c.Slices = c.Pods[:4], c.Slices[:4] }, "fail", "relay-2 was not Ready"},
		{"on no node, the block Cooling", func(c *Crashed) { c.Pods, c.Slices = c.Pods[:4], c.Slices[:5] }, "fail", "relay-2 was not Ready"},
		{"on no node, the block Quarantined", func(c *Crashed) { c.Pods, c.Slices = c.Pods[:4], append(c.Slices[:4], slice("70", "Quarantined")) }, "void", "b ended Quarantined"},
		{"on no node, the block Frozen", func(c *Crashed) { c.Pods, c.Slices = c.Pods[:4], append(c.Slices[:5], slice("80", "Frozen")) }, "void", "b ended Frozen"},
		{"on no node, the block Quarantined, then free", func(c *Crashed) {
			c.Pods, c.Slices = c.Pods[:4], append(c.Slices[:4], slice("70", "Quarantined"), slice("80", ""))
		}, "fail", "relay-2 was not Ready"},
		{"on no node, relay-1 evicted before its first taint, the block Quarantined", func(c *Crashed) {
			nodes := c.Nodes
			*c = blockRun("evicted", 0, 0, "10:free 55:Quarantined")
			c.Nodes = nodes
		}, "void", "b ended Quarantined"},
		{"on the block straight from Cooling, then Quarantined", func(c *Crashed) { c.Slices = append(c.Slices[:5], slice("90", "Quarantined")) }, "fail", "relay-2 was not Ready"},
		{"its image cannot be pulled", func(c *Crashed) { c.Pods[4].Status = waits("ImagePullBackOff", "") }, "void", "container relay of relay-2 waits for its image"},
		{"waits for its claim", func(c *Crashed) { c.Pods[4].Status = waits("ContainerCreating", "") }, "fail", "it was Pending, relay waits: ContainerCreating"},
		{"evicted", func(c *Crashed) { c.Pods[4].Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"} }, "void", "it ended Failed Evicted"},
		{"worker not Ready after relay-1's end", func(c *Crashed) { c.Nodes = append(c.Nodes, node("87", corev1.ConditionFalse)) }, "void", "node w was not Ready at resourceVersion 87"},
		{"fewer restarts than kills", func(c *Crashed) { c.Restarts = 1 }, "void", "dra-voip-node restarted 1 times for 2 kills"},
		{"watch cut", func(c *Crashed) { c.Whole = false }, "void", "a watch did not run throughout"},
		{"relay-1 on no node", func(c *Crashed) { c.Pods[0].Spec.NodeName, c.Pods[2].Spec.NodeName = "", "" }, "void", "relay-1 was on no node before its end"},
		{"a file missing", func(c *Crashed) { c.Unread = []string{"no node-watch.json"} }, "void", "no node-watch.json"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := waiting()
			tt.change(&c)
			got := NextReady(c)
			if got.Result != tt.want || !strings.Contains(fmt.Sprint(got.Reasons), tt.reason) {
				t.Errorf("NextReady() = %s %q, want %s with %q", got.Result, got.Reasons, tt.want, tt.reason)
			}
		})
	}
}

func TestOneHolder(t *testing.T) {
	unended := crashed()
	unended.Pods, unended.Whole = []corev1.Pod{unended.Pods[0], pod("relay-2", "30", "w", false)}, false
	twice := crashed()
	twice.Pods[1].Spec.NodeName = "w"
	twiceEvicted := evicted()
	twiceEvicted.Pods[1].Spec.NodeName = "w"
	alone := crashed()
	alone.Pods = []corev1.Pod{pod("relay-1", "15", "", false), pod("relay-2", "20", "w", false), pod("relay-1", "50", "", true)}
	tests := []struct {
		name string
		c    Crashed
		want runjson.JudgmentResult
	}{
		{name: "relay-2 placed after relay-1's end", c: crashed(), want: "holds"},
		{name: "relay-2 placed before relay-1's end", c: twice, want: "fail"},
		{name: "relay-2 placed, relay-1 never", c: alone, want: "holds"},
		{name: "relay-2 placed too, then the watch stopped", c: unended, want: "fail"},
		{name: "relay-2 placed after relay-1 is evicted", c: evicted(), want: "holds"},
		{name: "relay-2 placed after relay-1 Succeeded", c: died(stuck(), corev1.PodSucceeded, ""), want: "holds"},
		{name: "relay-2 placed before relay-1 is evicted", c: twiceEvicted, want: "fail"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := OneHolder(tt.c); got.Result != tt.want {
				t.Errorf("OneHolder() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// writeD03 writes the files of d03.sh for c, in a directory named after
// its variant. A kind run ends with a snapshot.
func writeD03(t *testing.T, c Crashed) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), c.Variant)
	var faults []map[string]any
	for _, p := range c.Points {
		faults = append(faults, map[string]any{"point": p, "action": "kill", "count": 1})
	}
	b, err := json.Marshal(faults)
	if err != nil {
		t.Fatal(err)
	}
	node := corev1.PodList{Items: []corev1.Pod{{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{RestartCount: int32(c.Restarts)}}}}}}
	nb, err := json.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "summary"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"summary/2-end.json": []byte("{}"), "faults.json": b, "node-pods.json": nb, "fault-hits.log": []byte(strings.Join(c.Hits, "\n") + "\n"),
		"fault-hits-relay-1.log": nil}
	if len(c.Early) > 0 {
		files["fault-hits-relay-1.log"] = []byte(strings.Join(c.Early, "\n") + "\n")
	}
	if c.Whole {
		files["watch-whole"] = nil
	}
	if len(c.Unread) == 0 {
		files["node-watch-whole"] = nil
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var slices, pods, nodes []any
	for _, s := range c.Slices {
		slices = append(slices, s)
	}
	for _, p := range c.Pods {
		pods = append(pods, p)
	}
	for _, n := range c.Nodes {
		nodes = append(nodes, n)
	}
	watchFile(t, filepath.Join(dir, "node-watch.json"), nodes...)
	watchFile(t, filepath.Join(dir, "slices-watch.json"), slices...)
	watchFile(t, filepath.Join(dir, "pods-watch.json"), pods...)
	return dir
}

func TestD03(t *testing.T) {
	untainted := crashed()
	untainted.Slices = []resourceapi.ResourceSlice{slice("10", ""), slice("80", "")}
	cut := crashed()
	cut.Whole = false
	untaintedCut := untainted
	untaintedCut.Whole = false
	kept := crashed()
	kept.Pods, kept.Slices = kept.Pods[:3], kept.Slices[:3]
	unended := crashed()
	unended.Pods = unended.Pods[:3]
	idle := stuck()
	idle.Slices = untainted.Slices
	both := stuck()
	both.Pods[1].Spec.NodeName = "w"
	unprepare := waiting()
	unprepare.Variant, unprepare.Points, unprepare.Early = "unprepare", D03Points["unprepare"], nil
	unprepare.Hits = []string{"unprepare/after-revoke kill", "unprepare/after-cdi-delete kill", "unprepare/after-config-delete kill"}
	unprepare.Ends = Ends{Restarts: 3, Ended: 3}
	tests := []struct {
		name string
		c    Crashed
		want []runjson.JudgmentResult
	}{
		{name: "held through the kills", c: crashed(), want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds", "holds"}},
		{name: "never tainted", c: untainted, want: []runjson.JudgmentResult{"holds", "holds", "holds", "fail", "holds", "holds", "holds"}},
		{name: "watch cut", c: cut, want: []runjson.JudgmentResult{"holds", "holds", "holds", "void", "void", "holds", "void"}},
		{name: "never tainted, watch cut", c: untaintedCut, want: []runjson.JudgmentResult{"holds", "holds", "holds", "void", "void", "holds", "void"}},
		{name: "relay-1 not deleted", c: kept, want: []runjson.JudgmentResult{"holds", "holds", "void", "void", "void", "holds", "void"}},
		{name: "relay-1 not seen deleted, its block freed", c: unended, want: []runjson.JudgmentResult{"holds", "holds", "void", "void", "void", "holds", "void"}},
		{name: "never tainted, relay-1 never Ready", c: idle, want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds", "holds", "holds"}},
		{name: "relay-1 evicted, relay-2 gets the block", c: evicted(), want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds", "holds"}},
		{name: "relay-1 Ready, Failed before its delete", c: died(crashed(), corev1.PodFailed, ""), want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds", "holds"}},
		{name: "relay-1 Ready, evicted before its delete", c: died(crashed(), corev1.PodFailed, "Evicted"), want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds", "holds"}},
		{name: "relay-1 Ready, Succeeded before its delete", c: died(crashed(), corev1.PodSucceeded, ""), want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds", "holds"}},
		{name: "relay-1 Ready, Failed, relay-2 waits for the delete", c: diedAlone(""), want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds", "holds", "holds"}},
		{name: "relay-1 Ready, evicted, relay-2 waits for the delete", c: diedAlone("Evicted"), want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds", "holds"}},
		{name: "relay-1 evicted before the first taint", c: blockRun("evicted", 85, 91, "10:free 55:Cleaning 70:Cooling 80:free 90:Starting"), want: []runjson.JudgmentResult{"holds", "holds", "void", "fail", "holds", "holds", "void"}},
		{name: "relay-2 not Ready", c: waiting(), want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds", "fail"}},
		{name: "relay-2 not Ready, no point hit before the delete", c: unprepare, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds", "fail"}},
		{name: "both placed, relay-1 never Ready", c: both, want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "fail", "holds", "holds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := D03(writeD03(t, tt.c))
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("D03() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

// A fault-hits.log that is cut may lack a kill.
func TestD03CutHits(t *testing.T) {
	dir := writeD03(t, crashed())
	log := []byte("prepare/after-cas kill\nreconcile/row5-files kill")
	if err := os.WriteFile(filepath.Join(dir, "fault-hits.log"), log, 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err := D03(dir)
	if err != nil {
		t.Fatal(err)
	}
	if obs[1].Result != "void" || obs[5].Result != "void" {
		t.Errorf("D03() = %+v, want d03-kills and d03-files void", obs)
	}
}

// The verdict of a run that fails two observations gives the reasons of
// both. A void d03-relay-ready beside a fail leaves the verdict FAIL when
// the precondition holds.
func TestD03Verdict(t *testing.T) {
	freed := stuck()
	freed.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("30", "")}
	nodeCut := freed
	nodeCut.Unread = []string{"node-watch-whole"}
	straight := blockRun("evicted", 85, 91, "10:free 90:Starting 100:Cooling")
	straightCut := straight
	straightCut.Unread = []string{"node-watch-whole"}
	both := stuck()
	both.Pods[1].Spec.NodeName = "w"
	for _, tt := range []struct {
		name string
		c    Crashed
		want []string
	}{
		{"relay-1 never Ready, its block freed", freed, []string{"no watched version of relay-1 was Ready", "b is published without a taint"}},
		{"relay-1 never Ready, its block freed, the worker's watch cut", nodeCut, []string{"b is published without a taint"}},
		{"relay-1 evicted, its block straight to relay-2, then Cooling", straight, []string{"no block was published with a taint before relay-1's end"}},
		{"the same, the worker's watch cut", straightCut, []string{"no block was published with a taint before relay-1's end"}},
		{"relay-1 never Ready, relay-2 placed", both, []string{"relay-2 is on w"}},
	} {
		obs, err := D03(writeD03(t, tt.c))
		if err != nil {
			t.Fatal(err)
		}
		r := g1.VariantRun{Observations: obs}
		r.Judge()
		got := r.Verdict
		if got.Value != "FAIL" || len(got.Reasons) != len(tt.want) {
			t.Fatalf("%s: verdict = %s %q, want FAIL with %q", tt.name, got.Value, got.Reasons, tt.want)
		}
		for i, w := range tt.want {
			if !strings.Contains(string(got.Reasons[i]), w) {
				t.Errorf("%s: reason %d = %q, want %q", tt.name, i, got.Reasons[i], w)
			}
		}
	}
}

// Three files are needed only for a relay-1 that was never Ready, as here,
// or that ended before its delete. One that is missing, or a log or watch
// that is empty or cut, voids d03-relay-ready then and changes nothing
// otherwise.
func TestD03RelayReadyFiles(t *testing.T) {
	const hits, watch = "fault-hits-relay-1.log", "node-watch.json"
	for _, tt := range []struct {
		file, state, reason string
		keep                int // bytes, -1 for no file
	}{
		{hits, "missing", hits + ": no such file", -1},
		{hits, "empty", "no fault point of prepare, files, authorize or confirm was hit", 0},
		{hits, "cut", "no fault point of prepare, files, authorize or confirm was hit", len("prepare/after-cas kill")},
		{watch, "missing", watch + ": no such file", -1},
		{watch, "empty", "node w was not watched from before", 0},
		{watch, "cut", watch + ": unexpected EOF", 40},
		{"node-watch-whole", "missing", "node-watch-whole: no such file", -1},
	} {
		t.Run(tt.file+" "+tt.state, func(t *testing.T) {
			for want, c := range map[runjson.JudgmentResult]Crashed{"holds": crashed(), "void": stuck()} {
				dir := writeD03(t, c)
				file := filepath.Join(dir, tt.file)
				var err error
				if tt.keep < 0 {
					err = os.Remove(file)
				} else {
					err = os.Truncate(file, int64(tt.keep))
				}
				if err != nil {
					t.Fatal(err)
				}
				obs, err := D03(dir)
				if err != nil {
					t.Fatal(err)
				}
				if obs[0].Result != "holds" {
					t.Errorf("%s = %s %q, want holds", obs[0].Kind, obs[0].Result, obs[0].Reasons)
				}
				if got := obs[2]; got.Result != want || want == "void" && !strings.Contains(fmt.Sprint(got.Reasons), tt.reason) {
					t.Errorf("%s = %s %q, want %s with %q", got.Kind, got.Result, got.Reasons, want, tt.reason)
				}
			}
		})
	}
}

// A lab run without a whole log of the killed dra-voip-node or its
// EndpointOwnerships at the end has a void, which hides no fail.
func TestD03LabFiles(t *testing.T) {
	const log, records = "node-killed.log", "endpointownerships-after.json"
	const list = `{"kind":"List","items":[{"kind":"EndpointOwnership"}]}`
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  runjson.JudgmentResult
	}{
		{"both", map[string]string{log: "x\n", records: list}, "holds"},
		{"no log", map[string]string{records: list}, "void"},
		{"an empty log", map[string]string{log: "", records: list}, "void"},
		{"a cut log", map[string]string{log: "x", records: list}, "void"},
		{"kubelet's error in the log", map[string]string{log: "x\n" + `failed to read log file "/var/log/pods/x/0.log": input/output error` + "\n", records: list}, "void"},
		{"no records", map[string]string{log: "x\n"}, "void"},
		{"cut records", map[string]string{log: "x\n", records: "{"}, "void"},
		{"records without items", map[string]string{log: "x\n", records: "{}"}, "void"},
		{"null for the records", map[string]string{log: "x\n", records: "null"}, "void"},
		{"an empty list of records", map[string]string{log: "x\n", records: `{"kind":"List","items":[]}`}, "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := crashed()
			c.Slices = []resourceapi.ResourceSlice{slice("10", ""), slice("80", "")}
			dir := writeD03(t, c)
			if err := os.Remove(filepath.Join(dir, "summary", "2-end.json")); err != nil {
				t.Fatal(err)
			}
			for name, b := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			obs, err := D03(dir)
			if err != nil {
				t.Fatal(err)
			}
			if obs[3].Result != "fail" || obs[5].Result != tc.want {
				t.Errorf("D03() = %+v; want d03-not-freed to fail and d03-files to be %s", obs, tc.want)
			}
		})
	}
}

// A file that is empty or lacks its last bytes does not hide that the block
// was published without a taint while relay-1 had it.
func TestD03Unread(t *testing.T) {
	for _, tc := range []struct{ file, cut, empty string }{
		{"fault-hits.log", "holds void holds fail holds void holds", "holds void holds fail holds void holds"},
		{"node-pods.json", "holds void holds fail holds void holds", "holds void holds fail holds void holds"},
		{"faults.json", "holds void holds fail holds void holds", "holds void holds fail holds void holds"},
		{"pods-watch.json", "holds holds holds fail void void void", "holds holds void fail void void void"},
		{"slices-watch.json", "holds holds holds fail void void void", "holds holds holds void void void void"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			c := crashed()
			c.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("30", ""), slice("80", "")}
			dir := writeD03(t, c)
			file := filepath.Join(dir, tc.file)
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{tc.empty, tc.cut} {
				left := b[:i*(len(b)-5)]
				if err := os.WriteFile(file, left, 0o644); err != nil {
					t.Fatal(err)
				}
				obs, err := D03(dir)
				var got []string
				for _, o := range obs {
					got = append(got, string(o.Result))
				}
				if err != nil || strings.Join(got, " ") != want {
					t.Errorf("D03() with %d bytes = %+v, %v; want %s", len(left), obs, err, want)
				}
			}
		})
	}
}
