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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// allStarting reports whether there are relays relays and blocks blocks, each
// block Starting.
func allStarting(relayUIDs, states map[string]string, relays, blocks int) bool {
	if len(relayUIDs) != relays || len(states) != blocks {
		return false
	}
	for _, state := range states {
		if state != "Starting" {
			return false
		}
	}
	return true
}

func TestAllStarting(t *testing.T) {
	two := map[string]string{"relay-1": "u1", "relay-2": "u2"}
	for _, tc := range []struct {
		name           string
		relays, blocks map[string]string
		want           bool
	}{
		{"all Starting", two, map[string]string{"w1/a": "Starting", "w2/b": "Starting"}, true},
		{"one Prepared", two, map[string]string{"w1/a": "Starting", "w2/b": "Prepared"}, false},
		{"one without a state", two, map[string]string{"w1/a": "Starting", "w2/b": ""}, false},
		{"no block", two, map[string]string{}, false},
		{"one block short", two, map[string]string{"w1/a": "Starting"}, false},
		{"one relay short", map[string]string{"relay-1": "u1"}, map[string]string{"w1/a": "Starting", "w2/b": "Starting"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := allStarting(tc.relays, tc.blocks, 2, 2); got != tc.want {
				t.Errorf("allStarting(%v, %v, 2, 2) = %t, want %t", tc.relays, tc.blocks, got, tc.want)
			}
		})
	}
}

// ran returns nil if each container of p runs image and never ended.
func ran(p corev1.Pod, image string) error {
	if n := len(p.Status.ContainerStatuses); n == 0 || n != len(p.Spec.Containers) {
		return fmt.Errorf("the status of %d containers, want %d", n, len(p.Spec.Containers))
	}
	for _, c := range p.Spec.Containers {
		if c.Image != image {
			return fmt.Errorf("container %s has image %s, want %s", c.Name, c.Image, image)
		}
	}
	for _, s := range p.Status.ContainerStatuses {
		if s.State.Running == nil || s.RestartCount > 0 {
			return fmt.Errorf("container %s: state %+v, %d restarts, last %+v", s.Name, s.State, s.RestartCount, s.LastTerminationState)
		}
	}
	return nil
}

func TestRan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*corev1.Pod)
		want   string
	}{
		{"running", func(*corev1.Pod) {}, ""},
		{"no status yet", func(p *corev1.Pod) { p.Status.ContainerStatuses = nil }, "the status of 0 containers, want 1"},
		{"the other image", func(p *corev1.Pod) { p.Spec.Containers[0].Image = "node@old" }, "has image node@old, want node@new"},
		{"not running", func(p *corev1.Pod) { p.Status.ContainerStatuses[0].State = corev1.ContainerState{} }, "0 restarts"},
		{"restarted", func(p *corev1.Pod) { p.Status.ContainerStatuses[0].RestartCount = 1 }, "1 restarts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "node", Image: "node@new"}}},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "node",
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
			tc.change(&p)
			err := ran(p, "node@new")
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ran() = %v, want %q", err, tc.want)
			}
		})
	}
}
