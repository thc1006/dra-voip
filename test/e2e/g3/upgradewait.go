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
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

const (
	upgradeSet   = "upgrade-relays-set"
	upgradeRelay = "upgrade-media-new-relay"
)

// onLab reports whether dir is of upgradelab.sh. Only it writes these
// files, kamailio-pods before relay-1.
func onLab(dir string) bool {
	return slices.ContainsFunc([]string{"base-values.yaml", "values-before.json", "media-before", "kamailio-pods", "kamailio-pods.txt", "last-call", "late.txt"},
		func(name string) bool { return exists(dir, name) })
}

// upgradeWaits judges what only a run of upgradelab.sh has: after each step
// the executor set every relay, a call went through relay-4, of the new
// build, Kamailio had the chart's strict-source, and the relays'
// RTPengines kept their arguments. late.txt names a wait for one of the
// first two that ran its whole time, after which the run stopped.
func upgradeWaits(dir string, u Upgrade) []g1.Observation {
	if !onLab(dir) {
		return nil
	}
	b, _ := os.ReadFile(filepath.Join(dir, "late.txt")) // without it no wait is known to have run out
	late := strings.TrimSpace(string(b))
	var fails, voids []string
	for _, s := range upgradeSteps {
		_, set := u.Marks[s.name+"-set"]
		switch {
		case late == "set-"+s.name && !u.pastSchema(s.name):
			fails = append(fails, "after the "+s.name+" the executor did not set every relay in time")
		case !set:
			voids = append(voids, "not known whether the executor set every relay after the "+s.name)
		}
	}
	return []g1.Observation{g1.NewObservation(upgradeSet, fails, voids), newRelay(dir, late), offerFlags(dir), rtpengineArgs(dir)}
}

// newRelay judges upgrade-media-new-relay. The last call is judged as any
// call is, whichever relay took it. relay-4's worker can be why it was not
// Ready.
func newRelay(dir, late string) g1.Observation {
	switch late {
	case "relay-4-ready":
		why := []string{"relay-4, of the new build, was not Ready in time"}
		worker, err := readReturn(dir, "worker-a", true)
		gaps := worker.Gaps()
		if err != nil {
			gaps = append(gaps, err.Error())
		}
		if len(gaps) > 0 {
			return g1.NewObservation(upgradeRelay, nil, append(why, gaps...))
		}
		return g1.NewObservation(upgradeRelay, why, nil)
	case "relay-4-candidate":
		return g1.NewObservation(upgradeRelay, []string{"relay-4, of the new build, was Ready and no candidate in time"}, nil)
	case "relay-4-calls":
		return g1.NewObservation(upgradeRelay, []string{"none of the calls after the steps went through relay-4, of the new build"}, nil)
	}
	name, err := os.ReadFile(filepath.Join(dir, "last-call"))
	if err != nil {
		return g1.NewObservation(upgradeRelay, nil, []string{fmt.Sprintf("no call through relay-4, of the new build: %v", err)})
	}
	return lossless(upgradeRelay, callRun(filepath.Join(dir, "call-"+strings.TrimSpace(string(name)), "run.json")))
}
