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
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// T01 judges the trial of the G3 runner on the lab: t01-ready, relay-1's
// Pod as t01.sh last read it is Ready on worker-a, and t01-call, the
// oracle call's G0b run, a smoke run, is ok in its lab/verdict.json, a
// whole verdict of that run.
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
	_, err := os.Stat(filepath.Join(dir, "call", "run.json"))
	// t01.sh places no call when relay-1 never became a candidate.
	if _, rerr := os.Stat(filepath.Join(dir, "relay.exit")); errors.Is(err, fs.ErrNotExist) && rerr == nil {
		return []g1.Observation{o, {Kind: "t01-call", Result: "fail", Reasons: []runjson.Reason{"acceptance-limit/t01-call: relay-1 never became a candidate"}}}, nil
	}
	return []g1.Observation{o, callOK("t01-call", filepath.Join(dir, "call"))}, nil
}

// callOK is an observation of kind that holds when the lab m01 run in dir
// is ok in its lab/verdict.json, a whole verdict of that run. Its smoke
// part, which has the call's own errors too, fails it. It is void when only
// the lab's other parts are not ok, or when either file cannot be read or
// used.
func callOK(kind, dir string) g1.Observation {
	c := g1.Observation{Kind: kind, Result: "holds"}
	run, err := decodeCall(filepath.Join(dir, "run.json"))
	var v lab.FinalVerdict
	if err == nil {
		err = readJSON(filepath.Join(dir, "lab", "verdict.json"), &v)
	}
	// The judge has no build ID of its own: the verdict's is not compared.
	if err == nil {
		err = v.Check(v.BuildID, string(run.RunID))
	}
	switch {
	case err != nil:
		c.Result, c.Reasons = "void", []runjson.Reason{runjson.Reason("observation-requirement/" + kind + ": " + err.Error())}
	case !v.OK:
		var failed []string
		for _, part := range v.Parts {
			if !part.OK {
				failed = append(failed, part.Name)
			}
		}
		why := []string{"the call's run is not ok: " + strings.Join(failed, ", ")}
		if slices.Contains(failed, "smoke") {
			return g1.NewObservation(kind, why, nil)
		}
		return g1.NewObservation(kind, nil, why)
	}
	return c
}
