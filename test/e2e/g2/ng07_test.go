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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	r := numbered("block-state", `{"block":"b1","from":"Starting","to":"Serving"}`, "block-state", `{"block":"b1","from":"Serving","to":"Quarantined"}`,
		"external-lock", `{}`)
	r[2].Realtime = time.Unix(180, 0).UnixNano()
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
		c.Record = append(c.Record, events.Event{Seq: uint64(len(c.Record) + 1), Realtime: int64(len(c.Record) + 1), Kind: kind, Data: json.RawMessage(data)})
	}
	// controller gives the new voip-controller a container that started age
	// seconds before the window's end, after restarts.
	controller := func(c *Crash, age int64, restarts int32) {
		c.Controllers[1].Status.ContainerStatuses = []corev1.ContainerStatus{{RestartCount: restarts,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(time.Unix(190-age, 0))}}}}
	}
	// planned: relay-1 ended by plan before the kill. For that alone,
	// relayEnded of internal/node moves a block from Draining to Cleaning.
	planned := func(c *Crash) {
		c.Failed.DeletionTimestamp = &metav1.Time{Time: time.Unix(40, 0)}
		c.Alive, c.Quarantines, c.Slices, c.Record = false, nil, c.Slices[:1], c.Record[:1]
		add(c, "block-state", `{"block":"b1","from":"Serving","to":"Draining"}`)
		add(c, "block-state", `{"block":"b1","from":"Draining","to":"Cleaning"}`)
		add(c, "external-lock", `{}`)
		c.Record[3].Realtime = c.WindowEnd.UnixNano()
	}
	// probe: the kill took a readiness probe, also a voip-relay. relay-1 ran
	// on until it was deleted.
	probe := func(c *Crash) {
		planned(c)
		c.Alive, c.Failed, c.Last = true, c.Before, c.Before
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
		{"second invocation unread", func(c *Crash) { c.Kubelet[1] = "" }, "void", "holds", "holds"},
		{"no crictl answer", func(c *Crash) { c.CrictlStart = "" }, "void", "holds", "holds"},
		{"relay-1 restarted instead", func(c *Crash) {
			c.Failed.Status.Phase, c.Failed.Status.ContainerStatuses[0].RestartCount = corev1.PodRunning, 1
		}, "holds", "holds", "fail"},
		{"same controller Pod", func(c *Crash) { c.Controllers[1] = c.Controllers[0] }, "void", "holds", "holds"},
		{"term not raised, controller never ran", func(c *Crash) { c.Terms[1] = 3 }, "void", "holds", "holds"},
		{"term not raised, controller ran", func(c *Crash) { c.Terms[1] = 3; controller(c, 180, 0) }, "holds", "holds", "fail"},
		{"term not raised, same controller Pod", func(c *Crash) {
			c.Terms[1], c.Controllers[1] = 3, c.Controllers[0]
			controller(c, 180, 0)
		}, "void", "holds", "holds"},
		{"term not raised, controller just started", func(c *Crash) { c.Terms[1] = 3; controller(c, 179, 0) }, "void", "holds", "holds"},
		{"term not raised, controller restarts", func(c *Crash) { c.Terms[1] = 3; controller(c, 125, 4) }, "holds", "holds", "fail"},
		{"Pod watch broke", func(c *Crash) { c.PodsWhole = false }, "holds", "holds", "void"},
		{"no slice seen", func(c *Crash) { c.Slices = nil }, "holds", "void", "holds"},
		{"slice watch broke", func(c *Crash) { c.SlicesWhole = false }, "holds", "void", "holds"},
		{"record with a gap", func(c *Crash) { c.Record = c.Record[1:] }, "holds", "void", "holds"},
		{"out of Quarantined after a gap", func(c *Crash) {
			c.Record = append(c.Record, events.Event{Seq: 9, Kind: "block-state", Data: json.RawMessage(`{"block":"b1","from":"Quarantined","to":"Cleaning"}`)})
		}, "holds", "fail", "holds"},
		{"prepared after the crash, record with a gap", func(c *Crash) {
			add(c, "prepare", `{"claims":["c1"]}`)
			c.Record = c.Record[1:]
		}, "holds", "fail", "holds"},
		{"never quarantined", func(c *Crash) { c.Record[1].Data = json.RawMessage(`{"block":"b2","to":"Quarantined"}`) }, "holds", "fail", "holds"},
		{"record ends before the window", func(c *Crash) { c.Record[2].Realtime-- }, "holds", "void", "holds"},
		{"record ends before Quarantined", func(c *Crash) { c.Record = c.Record[:1] }, "holds", "void", "holds"},
		{"prepared after the crash, record ends before the window", func(c *Crash) {
			c.Record = c.Record[:2]
			add(c, "prepare", `{"claims":["c1"]}`)
		}, "holds", "fail", "holds"},
		{"out of Quarantined", func(c *Crash) { add(c, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`) }, "holds", "fail", "holds"},
		{"record without the event of Quarantined", func(c *Crash) { c.Record = slices.Delete(c.Record, 1, 2) }, "holds", "void", "holds"},
		{"killed a probe", func(c *Crash) { probe(c) }, "void", "void", "holds"},
		{"killed a probe that was gone", func(c *Crash) { probe(c); c.Alive = false }, "void", "void", "holds"},
		{"killed a probe, relay-1 created again", func(c *Crash) { probe(c); c.Last.UID = "p2" }, "void", "fail", "fail"},
		{"killed a probe, rtpengine started again", func(c *Crash) { probe(c); c.Samples = append(c.Samples, Process{50, 5001, "rtpengine"}) },
			"void", "fail", "holds"},
		{"killed a probe, claim authorized again", func(c *Crash) {
			probe(c)
			add(c, "authorize-result", `{"claim":"c1","result":"OK"}`)
		}, "void", "fail", "holds"},
		{"ended by plan before the kill", func(c *Crash) { planned(c) }, "void", "void", "holds"},
		{"ended by plan, evicted", func(c *Crash) {
			planned(c)
			c.Failed.DeletionTimestamp = nil
			c.Failed.Status.Conditions = []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue}}
		}, "void", "void", "holds"},
		{"ended by plan, neither deleted nor evicted", func(c *Crash) { planned(c); c.Failed.DeletionTimestamp = nil }, "void", "fail", "holds"},
		{"ended by plan, claim prepared again", func(c *Crash) {
			planned(c)
			add(c, "prepare", `{"claims":["c1"]}`)
		}, "void", "fail", "holds"},
		{"killed process gone, record with a gap, not Quarantined", func(c *Crash) {
			planned(c)
			c.Record = slices.Delete(c.Record, 1, 3)
		}, "void", "void", "holds"},
		{"killed process gone, not Quarantined", func(c *Crash) {
			planned(c)
			c.Record = c.Record[:1]
			add(c, "external-lock", `{}`)
			c.Record[1].Realtime = c.WindowEnd.UnixNano()
		}, "void", "fail", "holds"},
		{"ended by plan, but the kill hit", func(c *Crash) { planned(c); c.Alive = true }, "holds", "fail", "holds"},
		{"killed a probe, taint lost", func(c *Crash) {
			probe(c)
			c.Slices = []resourceapi.ResourceSlice{slicePool("w1", "1", "Quarantined"), slicePool("w1", "2", "")}
		}, "void", "fail", "holds"},
		{"killed a probe, another pool tainted", func(c *Crash) {
			probe(c)
			c.Slices = append(c.Slices, slicePool("w2", "2", "Quarantined"))
		}, "void", "void", "holds"},
		{"killed a probe, another block tainted", func(c *Crash) {
			probe(c)
			sl := slicePool("w1", "2", "Quarantined")
			sl.Spec.Devices[0].Name = "b0"
			c.Slices = append(c.Slices, sl)
		}, "void", "void", "holds"},
		{"not Quarantined, relay container restarted", func(c *Crash) {
			probe(c)
			c.Last.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", RestartCount: 1}}
		}, "void", "fail", "fail"},
		{"not Quarantined, relay container ended", func(c *Crash) {
			probe(c)
			c.Last.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}}}}
		}, "void", "fail", "holds"},
		{"ended by plan, relay-1 created again", func(c *Crash) {
			planned(c)
			c.Failed.UID, c.Failed.DeletionTimestamp = "p2", nil
		}, "void", "void", "fail"},
		{"another block ended by plan", func(c *Crash) {
			planned(c)
			c.Record[2].Data = json.RawMessage(`{"block":"b0","from":"Draining","to":"Cleaning"}`)
		}, "void", "fail", "holds"},
		{"to Cleaning, not drained", func(c *Crash) {
			planned(c)
			c.Record[2].Data = json.RawMessage(`{"block":"b1","from":"Serving","to":"Cleaning"}`)
		}, "void", "fail", "holds"},
		{"drained, not to Cleaning", func(c *Crash) {
			planned(c)
			c.Record[2].Data = json.RawMessage(`{"block":"b1","from":"Draining","to":"Serving"}`)
		}, "void", "fail", "holds"},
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
		{"another claim's Prepare worked", func(c *Crash) { add(c, "prepare-result", `{"claim":"c2","cdiID":"dra.voip/relay=c2"}`) }, "holds", "holds", "holds"},
		{"claim unprepared after the crash", func(c *Crash) {
			add(c, "unprepare", `{"claims":["c1"]}`)
			add(c, "unprepare-result", `{"claim":"c1"}`)
		},
			"holds", "holds", "holds"},
		{"relay-1 recreated", func(c *Crash) { c.Last.UID = "p2" }, "holds", "holds", "fail"},
		{"relay-1 recreated before it was read as Failed", func(c *Crash) {
			c.Failed.UID, c.Failed.Status.Phase = "p2", corev1.PodRunning
		}, "holds", "holds", "fail"},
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

// crashFiles returns the files ng07.sh leaves for c.
func crashFiles(t *testing.T, c Crash) map[string]any {
	t.Helper()
	deleted := c.Before
	deleted.DeletionTimestamp = &metav1.Time{Time: time.Unix(70, 0)}
	files := map[string]any{"relay-1-before.json": c.Before, "relay-1-failed.json": c.Failed, "relay-1-last.json": c.Last,
		"window.json":            map[string]int64{"end": c.WindowEnd.UnixNano()},
		"crash.json":             map[string]any{"pid": c.Killed.PID, "startTicks": c.Killed.Ticks, "comm": c.Killed.Comm, "alive": c.Alive, "atTicks": c.KillTicks},
		"controller-before.json": corev1.PodList{Items: c.Controllers[:1]}, "controller-after.json": corev1.PodList{Items: c.Controllers[1:]},
		"controlterm-before.json":   v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: c.Terms[0]}},
		"controlterm-after.json":    v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: c.Terms[1]}},
		"pods-voip-ns1-before.json": corev1.PodList{Items: []corev1.Pod{c.Before}}, "ledger-voip-ns1.json": c.Ledger, "claim-relay-1.json": c.Claim,
		"mark.json": c.Mark, "objects/blockquarantines.json": quarantineList(c.Quarantines),
		"kubelet-invocation.txt": c.Kubelet[0] + "\n" + c.Kubelet[1] + "\n", "crictl-start.txt": c.CrictlStart,
		"watch-pods-voip-ns1.json": watchFile(t, append([]corev1.Pod{c.Failed, deleted}, c.Added...)), "watch-slices.json": watchFile(t, c.Slices),
		"samples-relay-1.tsv": samplesFile(c.Samples, c.SampledUntil), "node-end.log": logFile(t, c.Record)}
	if c.PodsWhole {
		files["watch-pods-voip-ns1.whole"] = ""
	}
	if c.SlicesWhole {
		files["watch-slices.whole"] = ""
	}
	return files
}

func TestNG07(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Crash)
		want   []string
	}{
		{"as it should", func(*Crash) {}, []string{"holds", "holds", "holds"}},
		{"relay-1 created again", func(c *Crash) { c.Added = []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: "p2"}}} },
			[]string{"holds", "holds", "fail"}},
		{"kubelet not restarted", func(c *Crash) { c.Kubelet[1] = c.Kubelet[0] }, []string{"void", "holds", "holds"}},
		{"pods watch broke", func(c *Crash) { c.PodsWhole = false }, []string{"holds", "holds", "void"}},
		{"samples end before the window", func(c *Crash) { c.SampledUntil = time.Unix(150, 0) }, []string{"holds", "void", "holds"}},
		{"relay-1 recreated", func(c *Crash) { c.Last.UID = "p2" }, []string{"holds", "holds", "fail"}},
		{"rtpengine in the crash's tick", func(c *Crash) { c.Samples = append(c.Samples, Process{50, c.KillTicks, "rtpengine"}) },
			[]string{"holds", "fail", "holds"}},
	} {
		c := crashRun()
		tc.change(&c)
		obs, err := NG07(writeFiles(t, crashFiles(t, c)))
		if err != nil {
			t.Fatalf("%s: NG07() = %v", tc.name, err)
		}
		var got []string
		for _, o := range obs {
			got = append(got, string(o.Result))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: NG07() = %v %v, want %v", tc.name, got, obs, tc.want)
		}
	}
}

// A relay created again fails the run, also when a watch broke or a step
// was missed. Without one, a missed step voids the run.
func TestNG07Verdict(t *testing.T) {
	again := func(c *Crash) {
		c.Added = []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: "p2"}}}
		c.Failed.UID, c.Failed.Status.Phase = "p2", corev1.PodRunning
	}
	// probe: relay-1 ran on, as the kill took a probe.
	probe := func(c *Crash) {
		c.Failed, c.Last, c.Record, c.Quarantines, c.Slices = c.Before, c.Before, slices.Delete(c.Record, 1, 2), nil, c.Slices[:1]
		c.Record[1].Seq = 2
	}
	for _, tc := range []struct {
		name   string
		change func(*Crash)
		want   runjson.VerdictValue
	}{
		{"created again", again, "FAIL"},
		{"created again, Pod watch broke", func(c *Crash) { again(c); c.PodsWhole = false }, "FAIL"},
		{"created again, killed process gone", func(c *Crash) { again(c); c.Alive = false }, "FAIL"},
		{"created again, kubelet invocation unread", func(c *Crash) { again(c); c.Kubelet[0] = "" }, "FAIL"},
		{"created again, no crictl answer", func(c *Crash) { again(c); c.CrictlStart = "" }, "FAIL"},
		{"created again, killed a probe", func(c *Crash) { probe(c); again(c) }, "FAIL"},
		{"killed process gone", func(c *Crash) { c.Alive = false }, "INVALID"},
		{"killed a probe", probe, "INVALID"},
		{"kubelet invocation unread", func(c *Crash) { c.Kubelet[0] = "" }, "INVALID"},
	} {
		c := crashRun()
		tc.change(&c)
		obs, err := NG07(writeFiles(t, crashFiles(t, c)))
		if err != nil {
			t.Fatal(err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); r.Verdict.Value != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, r.Verdict.Value, r.Verdict.Reasons, tc.want)
		}
	}
}

// Without the end of the window, how long the record and the samples had to
// go on is not known. What they show still fails the run.
func TestNG07NoWindowEnd(t *testing.T) {
	authorized := func(c *Crash) {
		c.Record = append(c.Record, events.Event{Seq: 4, Realtime: c.Record[2].Realtime, Kind: "authorize-result", Data: json.RawMessage(`{"claim":"c1","result":"OK"}`)})
	}
	for _, window := range []string{"{}", "null", `{"end":null}`} {
		for _, tc := range []struct {
			name   string
			change func(*Crash)
			want   runjson.JudgmentResult
		}{
			{"every file whole", func(*Crash) {}, "void"},
			{"samples stop at 150 s", func(c *Crash) { c.SampledUntil = time.Unix(150, 0) }, "void"},
			{"never Quarantined", func(c *Crash) { c.Record[1].Data = json.RawMessage(`{"block":"b2","to":"Quarantined"}`) }, "void"},
			{"authorized after the crash", authorized, "fail"},
		} {
			c := crashRun()
			tc.change(&c)
			files := crashFiles(t, c)
			files["window.json"] = window
			obs, err := NG07(writeFiles(t, files))
			if err != nil {
				t.Fatal(err)
			}
			if o := obs[1]; o.Result != tc.want {
				t.Errorf("%s, window.json %s: %s = %s %q, want %s", tc.name, window, o.Kind, o.Result, o.Reasons, tc.want)
			}
		}
	}
}

// voip-controller's Pod and term are needed from before the crash and from
// after it.
func TestNG07ControllerUnread(t *testing.T) {
	for _, file := range []string{"controller-before.json", "controller-after.json", "controlterm-before.json", "controlterm-after.json"} {
		for _, s := range []string{"{}", "null", `{"kind":"List","items":[]}`} {
			files := crashFiles(t, crashRun())
			files[file] = s
			obs, err := NG07(writeFiles(t, files))
			if err != nil {
				t.Fatal(err)
			}
			if o := obs[0]; o.Result != "void" || !strings.Contains(fmt.Sprint(o.Reasons), "was not read") {
				t.Errorf("%s in %s: %s = %s %q, want void", s, file, o.Kind, o.Result, o.Reasons)
			}
		}
	}
}

// Of voip-controller's Pods, the reader takes the one created last, also
// when it is not the first of the list.
func TestNG07NewestController(t *testing.T) {
	c := crashRun()
	files := crashFiles(t, c)
	old, recent := corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "c1", CreationTimestamp: metav1.NewTime(time.Unix(10, 0))}},
		corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "c2", CreationTimestamp: metav1.NewTime(time.Unix(20, 0))}}
	files["controller-after.json"] = corev1.PodList{Items: []corev1.Pod{recent, old}}
	files["controller-before.json"] = corev1.PodList{Items: []corev1.Pod{old}}
	got, err := readCrash(writeFiles(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if got.Controllers[0].UID != "c1" || got.Controllers[1].UID != "c2" {
		t.Errorf("controllers %s and %s, want c1 and c2", got.Controllers[0].UID, got.Controllers[1].UID)
	}
	files["controller-after.json"] = corev1.PodList{Items: []corev1.Pod{old, recent}}
	if got, err = readCrash(writeFiles(t, files)); err != nil || got.Controllers[1].UID != "c2" {
		t.Errorf("controller after %s, %v, want c2", got.Controllers[1].UID, err)
	}
}

// A run with a file missing has nothing to judge, which voids it.
func TestNG07MissingFile(t *testing.T) {
	files := crashFiles(t, crashRun())
	delete(files, "crash.json")
	if _, err := NG07(writeFiles(t, files)); err == nil || !strings.Contains(err.Error(), "crash.json") {
		t.Errorf("NG07() without crash.json = %v, want an error naming it", err)
	}
}

// A watch of the Pods that does not show relay-1 deleted missed events.
func TestNG07PodWatchEndsEarly(t *testing.T) {
	c := crashRun()
	for name, watch := range map[string]string{"empty": "", "before the deletion": watchFile(t, []corev1.Pod{c.Failed})} {
		files := crashFiles(t, c)
		files["watch-pods-voip-ns1.json"] = watch
		obs, err := NG07(writeFiles(t, files))
		if err != nil {
			t.Fatal(err)
		}
		if o := obs[2]; o.Result != "void" {
			t.Errorf("%s: %s got %s, want void", name, o.Kind, o.Result)
		}
	}
}

// A file that is missing or cut voids only what is read from it.
func TestNG07CutFile(t *testing.T) {
	recreated := crashRun()
	recreated.Added = []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: "p2"}}}
	restarted := crashRun()
	restarted.Samples = append(restarted.Samples, Process{50, restarted.KillTicks, "rtpengine"})
	moved := crashRun()
	moved.Record = append(moved.Record, events.Event{Seq: uint64(len(moved.Record) + 1), Kind: "block-state",
		Data: json.RawMessage(`{"block":"b1","from":"Quarantined","to":"Cleaning"}`)})
	early := crashRun()
	early.Record = early.Record[:1]
	once := crashRun()
	once.Kubelet[1] = ""
	never := crashRun()
	never.Record[1].Data = json.RawMessage(`{"block":"b2","to":"Quarantined"}`)
	const object, list = `{"type":"MOD`, "objects/blockquarantines.json"
	for _, tc := range []struct {
		name string
		c    Crash
		file string
		cut  string // added to the file, or list's text; the file is removed if this is empty
		want []string
	}{
		{"no record", crashRun(), "node-end.log", "", []string{"holds", "void", "holds"}},
		{"cut record", crashRun(), "node-end.log", events.Prefix + `{"seq":`, []string{"holds", "void", "holds"}},
		{"record cut before Quarantined", early, "node-end.log", events.Prefix + `{"seq":`, []string{"holds", "void", "holds"}},
		{"no samples", crashRun(), "samples-relay-1.tsv", "", []string{"holds", "void", "holds"}},
		{"cut samples", crashRun(), "samples-relay-1.tsv", "400 4", []string{"holds", "void", "holds"}},
		{"new rtpengine without its argv", crashRun(), "samples-relay-1.tsv", "401000000000 41 6000000 rtpengine?Z\n", []string{"holds", "void", "holds"}},
		{"bad sample line, then a good pass", crashRun(), "samples-relay-1.tsv", "400 4\n# at 401000000000 rc 0\n", []string{"holds", "void", "holds"}},
		{"bad sample line, then rtpengine started again", crashRun(), "samples-relay-1.tsv", "400 4\n401000000000 41 6000000 rtpengine\n", []string{"holds", "fail", "holds"}},
		{"no slices", crashRun(), "watch-slices.json", "", []string{"holds", "void", "holds"}},
		{"cut slices", crashRun(), "watch-slices.json", object, []string{"holds", "void", "holds"}},
		{"cut Pods", crashRun(), "watch-pods-voip-ns1.json", object, []string{"holds", "holds", "void"}},
		{"relay-1 created again, no record", recreated, "node-end.log", "", []string{"holds", "void", "fail"}},
		{"relay-1 created again, no kubelet invocation", recreated, "kubelet-invocation.txt", "", []string{"void", "holds", "fail"}},
		{"cut kubelet invocation", once, "kubelet-invocation.txt", "k", []string{"void", "holds", "holds"}},
		{"relay-1 created again, no crictl answer", recreated, "crictl-start.txt", "", []string{"void", "holds", "fail"}},
		{"relay-1 created again, no samples", recreated, "samples-relay-1.tsv", "", []string{"holds", "void", "fail"}},
		{"relay-1 created again, then the Pods cut", recreated, "watch-pods-voip-ns1.json", object, []string{"holds", "holds", "fail"}},
		{"rtpengine started again, then the samples cut", restarted, "samples-relay-1.tsv", "400 4", []string{"holds", "fail", "holds"}},
		{"out of Quarantined, then the record cut", moved, "node-end.log", events.Prefix + `{"seq":`, []string{"holds", "fail", "holds"}},
		{"no BlockQuarantines", crashRun(), list, "", []string{"holds", "void", "holds"}},
		{"cut BlockQuarantines", crashRun(), list, `{"items": [`, []string{"holds", "void", "holds"}},
		{"BlockQuarantines without items", crashRun(), list, "{}", []string{"holds", "void", "holds"}},
		{"BlockQuarantines with null items", crashRun(), list, `{"items": null}`, []string{"holds", "void", "holds"}},
		{"never Quarantined, no BlockQuarantines", never, list, "", []string{"holds", "fail", "holds"}},
		{"rtpengine started again, no BlockQuarantines", restarted, list, "", []string{"holds", "fail", "holds"}},
		{"rtpengine started again, no Pods", restarted, "watch-pods-voip-ns1.json", "", []string{"holds", "fail", "void"}},
		{"rtpengine started again, no slices", restarted, "watch-slices.json", "", []string{"holds", "fail", "holds"}},
	} {
		dir := writeFiles(t, crashFiles(t, tc.c))
		file := filepath.Join(dir, tc.file)
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if tc.file == list {
			b = nil
		}
		if err = os.Remove(file); tc.cut != "" {
			err = os.WriteFile(file, append(b, tc.cut...), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		obs, err := NG07(dir)
		if err != nil {
			t.Fatalf("%s: NG07() = %v", tc.name, err)
		}
		var got []string
		for _, o := range obs {
			got = append(got, string(o.Result))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: NG07() = %v %v, want %v", tc.name, got, obs, tc.want)
		}
	}
}
