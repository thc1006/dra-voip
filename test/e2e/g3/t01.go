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
	"path/filepath"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// T01 judges the trial of the G3 runner on the lab: t01-ready, relay-1's
// Pod as t01.sh last read it is Ready on worker-a, and t01-call, the
// oracle call's run is PASS.
func T01(dir string) ([]g1.Observation, error) {
	var p corev1.Pod
	if err := readJSON(filepath.Join(dir, "pod.json"), &p); err != nil {
		return nil, err
	}
	o := g1.Observation{Kind: "t01-ready", Result: "holds"}
	ready := slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
	if !ready || p.Spec.NodeName != "worker-a" {
		o.Result, o.Reasons = "fail", []runjson.Reason{runjson.Reason("acceptance-limit/t01-ready: relay-1 on node " + p.Spec.NodeName + " is not Ready on worker-a")}
	}
	var call struct{ Verdict *runjson.Verdict }
	if err := readJSON(filepath.Join(dir, "call", "run.json"), &call); err != nil {
		return nil, err
	}
	c := g1.Observation{Kind: "t01-call", Result: "holds"}
	switch {
	case call.Verdict == nil:
		c.Result, c.Reasons = "void", []runjson.Reason{"observation-requirement/t01-call: the call's run has no verdict"}
	case call.Verdict.Value != "PASS":
		c.Result, c.Reasons = "fail", []runjson.Reason{runjson.Reason("acceptance-limit/t01-call: the call is " + string(call.Verdict.Value))}
	}
	return []g1.Observation{o, c}, nil
}
