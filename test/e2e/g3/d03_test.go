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
	"testing"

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
		p.DeletionTimestamp = &metav1.Time{}
	}
	return p
}

// crashed is a run in which relay-1 held the block through two kills,
// was deleted at resourceVersion 50, and relay-2 got the block after
// Cooling.
func crashed() Crashed {
	return Crashed{
		Points:   []string{"prepare/after-intent", "prepare/after-cas"},
		Hits:     []string{"prepare/after-intent kill", "prepare/after-cas kill"},
		Restarts: 2,
		Slices: []resourceapi.ResourceSlice{slice("10", ""), slice("20", "Starting"), slice("40", "Starting"),
			slice("60", "Cleaning"), slice("70", "Cooling"), slice("80", ""), slice("90", "Starting")},
		Pods:  []corev1.Pod{pod("relay-1", "15", "w", false), pod("relay-2", "16", "", false), pod("relay-1", "50", "w", true), pod("relay-2", "85", "w", false)},
		Whole: true,
	}
}

func TestD03Precondition(t *testing.T) {
	missed := crashed()
	missed.Hits = missed.Hits[:1]
	missed.Restarts = 1
	kept := crashed()
	kept.Pods = kept.Pods[:2]
	cut := crashed()
	cut.Whole = false
	tests := []struct {
		name string
		c    Crashed
		want runjson.JudgmentResult
	}{
		{"all hit", crashed(), "holds"},
		{"a point not hit", missed, "void"},
		{"relay-1 not deleted", kept, "void"},
		{"watch cut", cut, "void"},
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
	early.Slices = append(early.Slices[:2], slice("30", ""), slice("40", "Starting"))
	straight := crashed()
	straight.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("60", ""), slice("90", "Starting")}
	quarantined := crashed()
	quarantined.Slices = []resourceapi.ResourceSlice{slice("20", "Starting"), slice("30", "Quarantined"), slice("60", "Quarantined")}
	tests := []struct {
		name string
		c    Crashed
		want runjson.JudgmentResult
	}{
		{"through Cooling", crashed(), "holds"},
		{"freed while held", early, "fail"},
		{"freed without Cooling", straight, "fail"},
		{"quarantined", quarantined, "holds"},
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
	twice.Pods = append(twice.Pods, pod("relay-2", "30", "w", false))
	if got := OneHolder(crashed()); got.Result != "holds" {
		t.Errorf("OneHolder() of relay-2 placed after relay-1's end = %s %q, want holds", got.Result, got.Reasons)
	}
	if got := OneHolder(twice); got.Result != "fail" {
		t.Errorf("OneHolder() of relay-2 placed before relay-1's end = %s, want fail", got.Result)
	}
}
