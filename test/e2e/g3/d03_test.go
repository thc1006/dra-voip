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

func TestD03Precondition(t *testing.T) {
	missed := crashed()
	missed.Hits = missed.Hits[:1]
	missed.Restarts = 1
	unrestarted := crashed()
	unrestarted.Restarts = 1
	kept := crashed()
	kept.Pods = kept.Pods[:3]
	cut := crashed()
	cut.Whole = false
	none := crashed()
	none.Points, none.Hits, none.Restarts = nil, nil, 0
	// with is crashed with cd as the conditions of the Pod named name at 45.
	with := func(name string, cd corev1.PodCondition) Crashed {
		c := crashed()
		c.Pods[2] = pod(name, "45", "w", false)
		c.Pods[2].Status.Conditions = []corev1.PodCondition{cd}
		return c
	}
	tests := []struct {
		name string
		c    Crashed
		want runjson.JudgmentResult
	}{
		{name: "all hit", c: crashed(), want: "holds"},
		{name: "a point not hit", c: missed, want: "void"},
		{name: "fewer restarts than kills", c: unrestarted, want: "void"},
		{name: "relay-1 not deleted", c: kept, want: "void"},
		{name: "watch cut", c: cut, want: "void"},
		{name: "no point", c: none, want: "void"},
		{name: "only relay-2 Ready", c: with("relay-2", corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue}), want: "void"},
		{name: "relay-1 not Ready", c: with("relay-1", corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionFalse}), want: "void"},
		{name: "relay-1 only scheduled", c: with("relay-1", corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}), want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := D03Precondition(tt.c); got.Result != tt.want {
				t.Errorf("D03Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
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
	idle := crashed()
	idle.Slices, idle.Pods[2] = untainted.Slices, pod("relay-1", "45", "w", false)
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
	idle := crashed()
	idle.Slices, idle.Pods[2] = untainted.Slices, pod("relay-1", "45", "w", false)
	tests := []struct {
		name string
		c    Crashed
		want []runjson.JudgmentResult
	}{
		{name: "held through the kills", c: crashed(), want: []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{name: "never tainted", c: untainted, want: []runjson.JudgmentResult{"holds", "fail", "holds"}},
		{name: "watch cut", c: cut, want: []runjson.JudgmentResult{"void", "holds", "holds"}},
		{name: "never tainted, relay-1 never Ready", c: idle, want: []runjson.JudgmentResult{"void", "holds", "holds"}},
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
