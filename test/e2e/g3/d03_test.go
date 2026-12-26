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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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

// crashed is a run in which relay-1 held the block through two kills,
// was Ready at resourceVersion 45 and deleted at 50, and relay-2 got the
// block after Cooling.
func crashed() Crashed {
	return Crashed{
		Points:   []string{"prepare/after-intent", "prepare/after-cas"},
		Hits:     []string{"prepare/after-intent kill", "prepare/after-cas kill"},
		Restarts: 2,
		Slices: []resourceapi.ResourceSlice{slice("10", ""), slice("20", "Starting"), slice("40", "Starting"),
			slice("60", "Cleaning"), slice("70", "Cooling"), slice("80", ""), slice("90", "Starting")},
		Pods: []corev1.Pod{pod("relay-1", "15", "w", false), pod("relay-2", "16", "", false), ready(pod("relay-1", "45", "w", false)),
			pod("relay-1", "50", "w", true), pod("relay-2", "85", "w", false)},
		Whole: true,
	}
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

func TestD03Precondition(t *testing.T) {
	tests := []struct {
		name   string
		run    func() Crashed
		change func(*Crashed)
		want   runjson.JudgmentResult
	}{
		{"all hit", crashed, func(*Crashed) {}, "holds"},
		{"a point not hit", crashed, func(c *Crashed) { c.Hits, c.Restarts = c.Hits[:1], 1 }, "void"},
		{"fewer restarts than kills", crashed, func(c *Crashed) { c.Restarts = 1 }, "void"},
		{"relay-1 not deleted", crashed, func(c *Crashed) { c.Pods = c.Pods[:3] }, "void"},
		{"watch cut", crashed, func(c *Crashed) { c.Whole = false }, "void"},
		{"no point", crashed, func(c *Crashed) { c.Points, c.Hits, c.Restarts = nil, nil, 0 }, "void"},
		{"relay-1 never Ready", stuck, func(*Crashed) {}, "holds"},
		{"relay-1 evicted, not deleted", evicted, func(c *Crashed) { c.Pods = c.Pods[:5] }, "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.run()
			tt.change(&c)
			if got := D03Precondition(c); got.Result != tt.want {
				t.Errorf("D03Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// waits is the status of a Pod whose container relay waits.
func waits(reason, message string) corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
		{Name: "relay", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: message}}}}}
}

func TestRelayReady(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Crashed)
		want   runjson.JudgmentResult
		reason string
	}{
		{"never Ready", func(*Crashed) {}, "void", "no watched version of relay-1 was Ready"},
		{"only relay-2 Ready", func(c *Crashed) { c.Pods[4] = ready(c.Pods[4]) }, "void", "no watched version of relay-1 was Ready"},
		{"Ready only as the next Pod of its name", func(c *Crashed) { c.Pods = append(c.Pods, ready(pod("relay-1", "90", "w", false))) }, "void", "no watched version of relay-1 was Ready"},
		{"waits for its claim", func(c *Crashed) { c.Pods[3].Status = waits("ContainerCreating", "") }, "void", "it ended Pending, relay waits: ContainerCreating"},
		{"its image cannot be pulled", func(c *Crashed) { c.Pods[3].Status = waits("ImagePullBackOff", "dial tcp: i/o timeout") }, "void", "relay waits: ImagePullBackOff dial tcp: i/o timeout"},
		{"an init container's image cannot be pulled", func(c *Crashed) {
			st := waits("ErrImagePull", "not found")
			c.Pods[3].Status = corev1.PodStatus{Phase: st.Phase, InitContainerStatuses: st.ContainerStatuses}
		}, "void", "relay waits: ErrImagePull not found"},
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

func TestNotFreed(t *testing.T) {
	early := crashed()
	early.Slices = append(early.Slices[:2:2], slice("30", ""), slice("40", "Starting"))
	straight := crashed()
	straight.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("60", ""), slice("90", "Starting")}
	cooledEarly := crashed()
	cooledEarly.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("40", "Cooling"), slice("60", ""), slice("90", "Starting")}
	quarantined := crashed()
	quarantined.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("30", "Quarantined"), slice("60", "Quarantined")}
	untainted := crashed()
	untainted.Slices = []resourceapi.ResourceSlice{slice("10", ""), slice("80", "")}
	idle := stuck()
	idle.Slices = untainted.Slices
	freedEvicted := evicted()
	freedEvicted.Slices = append(freedEvicted.Slices[:2:2], slice("30", ""), slice("40", "Starting"))
	coolingEvicted := evicted()
	coolingEvicted.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("48", "Cleaning"), slice("49", "Cooling"), slice("80", "")}
	heldAgain := evicted()
	heldAgain.Slices = []resourceapi.ResourceSlice{slice("20", "Cooling"), slice("40", "Starting"), slice("80", "")}
	lateTaint := crashed()
	lateTaint.Slices = []resourceapi.ResourceSlice{slice("10", ""), slice("55", "Cleaning"), slice("70", "Cooling"), slice("80", "")}
	tests := []struct {
		name string
		c    Crashed
		want runjson.JudgmentResult
	}{
		{name: "through Cooling", c: crashed(), want: "holds"},
		{name: "freed while held", c: early, want: "fail"},
		{name: "freed without Cooling", c: straight, want: "fail"},
		{name: "Cooling only before relay-1's end", c: cooledEarly, want: "fail"},
		{name: "quarantined", c: quarantined, want: "holds"},
		{name: "never tainted", c: untainted, want: "fail"},
		{name: "never tainted, relay-1 never Ready", c: idle, want: "holds"},
		{name: "first taint after relay-1's end", c: lateTaint, want: "fail"},
		{name: "through Cooling before an evicted relay-1 is deleted", c: evicted(), want: "holds"},
		{name: "freed before relay-1 is evicted", c: freedEvicted, want: "fail"},
		{name: "Cooling already when relay-1 is evicted", c: coolingEvicted, want: "void"},
		{name: "Cooling, held again, freed once relay-1 is evicted", c: heldAgain, want: "fail"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NotFreed(tt.c); got.Result != tt.want {
				t.Errorf("NotFreed() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestOneHolder(t *testing.T) {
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

// writeD03 writes the files of d03.sh for c.
func writeD03(t *testing.T, c Crashed) string {
	t.Helper()
	dir := t.TempDir()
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
	files := map[string][]byte{"faults.json": b, "node-pods.json": nb, "fault-hits.log": []byte(strings.Join(c.Hits, "\n") + "\n")}
	if c.Whole {
		files["watch-whole"] = nil
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var slices, pods []any
	for _, s := range c.Slices {
		slices = append(slices, s)
	}
	for _, p := range c.Pods {
		pods = append(pods, p)
	}
	watchFile(t, filepath.Join(dir, "slices-watch.json"), slices...)
	watchFile(t, filepath.Join(dir, "pods-watch.json"), pods...)
	return dir
}

func TestD03(t *testing.T) {
	untainted := crashed()
	untainted.Slices = []resourceapi.ResourceSlice{slice("10", ""), slice("80", "")}
	cut := crashed()
	cut.Whole = false
	idle := stuck()
	idle.Slices = untainted.Slices
	both := stuck()
	both.Pods[1].Spec.NodeName = "w"
	tests := []struct {
		name string
		c    Crashed
		want []runjson.JudgmentResult
	}{
		{name: "held through the kills", c: crashed(), want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds"}},
		{name: "never tainted", c: untainted, want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds"}},
		{name: "watch cut", c: cut, want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "never tainted, relay-1 never Ready", c: idle, want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "relay-1 evicted, relay-2 gets the block", c: evicted(), want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "relay-1 Ready, Failed before its delete", c: died(crashed(), corev1.PodFailed, ""), want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "relay-1 Ready, evicted before its delete", c: died(crashed(), corev1.PodFailed, "Evicted"), want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "relay-1 Ready, Succeeded before its delete", c: died(crashed(), corev1.PodSucceeded, ""), want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "both placed, relay-1 never Ready", c: both, want: []runjson.JudgmentResult{"holds", "void", "holds", "fail"}},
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

// A kill whose line in fault-hits.log is cut does not count.
func TestD03CutHits(t *testing.T) {
	dir := writeD03(t, crashed())
	log := []byte("prepare/after-intent kill\nprepare/after-cas kill")
	if err := os.WriteFile(filepath.Join(dir, "fault-hits.log"), log, 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err := D03(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(obs[0].Reasons); !strings.Contains(got, "fault point prepare/after-cas was not hit") {
		t.Errorf("d03-precondition = %s %s, want void for prepare/after-cas", obs[0].Result, got)
	}
}
