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
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// StartDeadline judges g3-start-deadline from the Pods of a run that
// holds a relay bound and not started on purpose, as D03 does:
// voip-controller would abort it after --relay-start-deadline, so every
// voip-controller Pod runs with 0, or without the flag, which a chart
// before it lacks.
func StartDeadline(pods []corev1.Pod) g1.Observation {
	o := g1.Observation{Kind: "g3-start-deadline", Result: "holds"}
	void := func(format string, args ...any) {
		o.Result = "void"
		o.Reasons = append(o.Reasons, runjson.Reason("execution/g3-start-deadline: "+fmt.Sprintf(format, args...)))
	}
	seen := false
	for _, p := range pods {
		if p.Labels["app.kubernetes.io/name"] != "voip-controller" {
			continue
		}
		seen = true
		for _, c := range p.Spec.Containers {
			for _, a := range c.Args {
				v, ok := strings.CutPrefix(a, "--relay-start-deadline=")
				if d, err := time.ParseDuration(v); ok && (err != nil || d != 0) {
					void("%s runs with --relay-start-deadline=%s", p.Name, v)
				}
			}
		}
	}
	if !seen {
		void("no voip-controller Pod was seen")
	}
	return o
}
