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

package g2

import (
	"encoding/json"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// crashRun returns an NG07 run that holds: relay-1's voip-relay killed,
// kubelet and voip-controller restarted, block b1 Quarantined and
// tainted, and relay-1 neither restarted nor created again.
func crashRun() Crash {
	ready := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: "p1"},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "relay"}}}}
	failed := ready
	failed.Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "relay"}}}
	r := numbered("block-state", `{"block":"b1","from":"Starting","to":"Serving"}`, "block-state", `{"block":"b1","from":"Serving","to":"Quarantined"}`)
	return Crash{Before: ready, Failed: failed, Last: failed,
		Killed: Process{PID: 30, Ticks: 90, Comm: "voip-relay"}, KillTicks: 5000, Alive: true,
		Kubelet: [2]string{"k1", "k2"}, CrictlStart: "FATA container is not in created state",
		Controllers: [2]corev1.Pod{{ObjectMeta: metav1.ObjectMeta{UID: "c1"}}, {ObjectMeta: metav1.ObjectMeta{UID: "c2"}}},
		Terms:       [2]int64{3, 4}, PodsWhole: true,
		Ledger:  corev1.ConfigMap{Data: map[string]string{"relay-1": "p1"}},
		Claim:   secondStart().Claim,
		Samples: []Process{{30, 90, "voip-relay"}, {40, 100, "rtpengine"}}, SampledUntil: time.Unix(200, 0), WindowEnd: time.Unix(190, 0),
		Record: r, Mark: r[0],
		Quarantines: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "UnplannedEnd"}}},
		Slices:      []resourceapi.ResourceSlice{slicePool("w1", "1", ""), slicePool("w1", "2", "Quarantined")}, SlicesWhole: true}
}

func TestCrash(t *testing.T) {
	add := func(c *Crash, kind, data string) {
		c.Record = append(c.Record, events.Event{Seq: uint64(len(c.Record) + 1), Kind: kind, Data: json.RawMessage(data)})
	}
	for _, tc := range []struct {
		name                       string
		change                     func(*Crash)
		setup, stays, notRecreated runjson.JudgmentResult
	}{
		{"as it should", func(*Crash) {}, "holds", "holds", "holds"},
		{"relay-1 not Ready", func(c *Crash) { c.Before.Status.Conditions = nil }, "void", "holds", "holds"},
		{"killed process gone", func(c *Crash) { c.Alive = false }, "void", "holds", "holds"},
		{"killed the rtpengine", func(c *Crash) { c.Killed.Comm = "rtpengine" }, "void", "holds", "holds"},
		{"relay-1 not Failed", func(c *Crash) { c.Failed.Status.Phase = corev1.PodRunning }, "void", "holds", "holds"},
		{"kubelet not restarted", func(c *Crash) { c.Kubelet[1] = "k1" }, "void", "holds", "holds"},
		{"no kubelet invocation", func(c *Crash) { c.Kubelet = [2]string{} }, "void", "holds", "holds"},
		{"first invocation unread", func(c *Crash) { c.Kubelet[0] = "" }, "void", "holds", "holds"},
		{"no crictl answer", func(c *Crash) { c.CrictlStart = "" }, "void", "holds", "holds"},
		{"same controller Pod", func(c *Crash) { c.Controllers[1] = c.Controllers[0] }, "void", "holds", "holds"},
		{"term not raised", func(c *Crash) { c.Terms[1] = 3 }, "void", "holds", "holds"},
		{"Pod watch broke", func(c *Crash) { c.PodsWhole = false }, "void", "holds", "holds"},
		{"slice watch broke", func(c *Crash) { c.SlicesWhole = false }, "void", "void", "holds"},
		{"record with a gap", func(c *Crash) { c.Record = c.Record[1:] }, "holds", "void", "holds"},
		{"never quarantined", func(c *Crash) { c.Record = c.Record[:1] }, "holds", "fail", "holds"},
		{"out of Quarantined", func(c *Crash) { add(c, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`) }, "holds", "fail", "holds"},
		{"no BlockQuarantine", func(c *Crash) { c.Quarantines = nil }, "holds", "fail", "holds"},
		{"authorized after the crash", func(c *Crash) { add(c, "authorize-result", `{"claim":"c1","result":"OK","epoch":"e2"}`) }, "holds", "fail", "holds"},
		{"another claim authorized", func(c *Crash) { add(c, "authorize-result", `{"claim":"c2","result":"OK"}`) }, "holds", "holds", "holds"},
		{"refused after the crash", func(c *Crash) { add(c, "authorize-result", `{"claim":"c1","result":"AlreadyAuthorized"}`) }, "holds", "holds", "holds"},
		{"rtpengine after the crash", func(c *Crash) { c.Samples = append(c.Samples, Process{50, 5001, "rtpengine"}) }, "holds", "fail", "holds"},
		{"old rtpengine listed again", func(c *Crash) { c.Samples = append(c.Samples, Process{40, 100, "rtpengine"}) }, "holds", "holds", "holds"},
		{"taint lost", func(c *Crash) { c.Slices = append(c.Slices, slicePool("w1", "3", "")) }, "holds", "fail", "holds"},
		{"samples end at the crash", func(c *Crash) { c.SampledUntil = time.Unix(50, 0) }, "holds", "void", "holds"},
		{"prepared after the crash", func(c *Crash) { add(c, "prepare", `{"claims":["c1"]}`) }, "holds", "fail", "holds"},
		{"another claim prepared", func(c *Crash) { add(c, "prepare", `{"claims":["c2"]}`) }, "holds", "holds", "holds"},
		{"claim's Prepare worked", func(c *Crash) { add(c, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`) }, "holds", "fail", "holds"},
		{"claim's Prepare refused", func(c *Crash) { add(c, "prepare-result", `{"claim":"c1","error":"x"}`) }, "holds", "holds", "holds"},
		{"relay-1 recreated", func(c *Crash) { c.Last.UID = "p2" }, "holds", "holds", "fail"},
		{"restarted after the first read", func(c *Crash) {
			c.Last.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", RestartCount: 1}}
		},
			"holds", "holds", "fail"},
		{"Pod added", func(c *Crash) { c.Added = []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: "p2"}}} }, "holds", "holds", "fail"},
		{"container restarted", func(c *Crash) { c.Failed.Status.ContainerStatuses[0].RestartCount = 1 }, "holds", "holds", "fail"},
		{"ledger rewritten", func(c *Crash) { c.Ledger.Data["relay-1"] = "p2" }, "holds", "holds", "fail"},
		{"ledger lost relay-1", func(c *Crash) { c.Ledger.Data = nil }, "holds", "holds", "fail"},
	} {
		c := crashRun()
		tc.change(&c)
		for _, j := range []struct {
			judge func(Crash) g1.Observation
			want  runjson.JudgmentResult
		}{{CrashSetup, tc.setup}, {StaysQuarantined, tc.stays}, {NotRecreated, tc.notRecreated}} {
			if o := j.judge(c); o.Result != j.want {
				t.Errorf("%s: %s got %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, j.want)
			}
		}
	}
}
