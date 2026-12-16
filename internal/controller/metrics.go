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
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/metrics"
)

// observeReady observes the time from pod's PodScheduled condition to its
// Ready condition, if it has both.
func observeReady(pod *corev1.Pod) {
	var scheduled, ready time.Time
	for _, c := range pod.Status.Conditions {
		switch c.Type {
		case corev1.PodScheduled:
			scheduled = c.LastTransitionTime.Time
		case corev1.PodReady:
			ready = c.LastTransitionTime.Time
		}
	}
	if !scheduled.IsZero() && !ready.IsZero() {
		metrics.AllocationToReadySeconds.Observe(ready.Sub(scheduled).Seconds())
	}
}
