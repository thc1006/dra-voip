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
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/cache"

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

// podReady is true for a Pod whose Ready condition is True.
func podReady(p *corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

// observeFirstReady calls observeReady for a relay Pod that turns Ready
// from old to cur, once per Pod.
func (r *Relays) observeFirstReady(old, cur any) {
	p := cur.(*corev1.Pod)
	if _, relay := p.Annotations[admittedByAnnotation]; !relay || podReady(old.(*corev1.Pod)) || !podReady(p) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ready[p.UID] {
		r.ready[p.UID] = true
		observeReady(p)
	}
}

// skipBound keeps observeFirstReady from observing the Pod obj if it was bound
// to a node before this process first saw it: it may have been Ready before.
func (r *Relays) skipBound(obj any) {
	if p := obj.(*corev1.Pod); p.Spec.NodeName != "" {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.ready[p.UID] = true
	}
}

// forgetReady forgets the deleted Pod obj.
func (r *Relays) forgetReady(obj any) {
	if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = d.Obj
	}
	if p, ok := obj.(*corev1.Pod); ok {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.ready, p.UID)
	}
}
