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
	"path/filepath"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/faults"
)

// Q04 judges a run on the lab where a later call got the relay port that
// ua-b, which got no BYE of the first call, still sent to. q04-reuse
// holds when that happened and ua-b's packets reached the port while the
// later call lasted, with Kamailio's strict-source as the variant, dir's
// name, says; what became of them is in reuse.json, and is not judged.
// q04-block-end fails as q02-block-end does, but needs neither ua-b nor
// the drops to go on until the block's end. It also takes a quarantine
// for conflicting evidence, which ua-b's packets may cause.
func Q04(dir string) ([]g1.Observation, error) {
	at, unmarked := marks(filepath.Join(dir, "marks.tsv"))
	fails, unseen, _, err := blockEnd(dir, at, "CleaningDeadline", "CleaningEvidenceConflict")
	if err != nil {
		return nil, err
	}
	// Another file that cannot be read voids the reuse only.
	var voids []string
	if unmarked != nil {
		voids, unseen = append(voids, unmarked.Error()), append(unseen, unmarked.Error())
	}
	var run faults.PortReuseRun
	if err := readJSON(filepath.Join(dir, "reuse.json"), &run); err != nil {
		voids = append(voids, err.Error())
	}
	switch {
	case run.NotCovered != "":
		voids = append(voids, run.NotCovered)
	case run.Reuse == nil || run.Stale == 0:
		voids = append(voids, "reuse.json shows no reuse with old packets in it")
	}
	if _, ok := at["ended"]; !ok {
		voids = append(voids, "the driver did not see the calls end")
	}
	var pods corev1.PodList
	if err := readJSON(filepath.Join(dir, "kamailio-pods.json"), &pods); err != nil {
		voids = append(voids, err.Error())
	}
	strict := filepath.Base(dir) == "strict-source"
	if len(pods.Items) != 1 || !slices.ContainsFunc(pods.Items[0].Spec.Containers, func(c corev1.Container) bool {
		return c.Name == "kamailio" && slices.Contains(c.Args, "WITH_STRICT_SOURCE") == strict
	}) {
		voids = append(voids, fmt.Sprintf("Kamailio did not run as %s asks", filepath.Base(dir)))
	}
	cut, err := cutUntil(filepath.Join(dir, "cut", "injections", "faults.json"), at["ended"], "bye-to-ua-b", "bye-from-ua-b")
	if err != nil {
		voids = append(voids, err.Error())
	}
	return []g1.Observation{g1.NewObservation("q04-reuse", nil, slices.Concat(voids, cut)), g1.NewObservation("q04-block-end", fails, unseen)}, nil
}
