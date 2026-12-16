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
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// upgradeSteps are upgrade.sh's steps in order, and whether each leaves
// HEAD's build running rather than the base's.
var upgradeSteps = []struct {
	name string
	head bool
}{{"upgrade", true}, {"rollback", false}, {"upgrade-2", true}}

// Upgrade is what upgrade.sh's run saw: the dra-voip-node and
// voip-controller images of the base and of HEAD, the script's marks and
// the cluster before the first step. Calls and After hold each step's
// call and the cluster after it, by the step's name.
type Upgrade struct {
	Base, Head [2]string
	Marks      map[string]time.Time
	Before     Cluster
	Calls      map[string]runjson.Run
	After      map[string]Cluster
}

// UpgradePrecondition judges upgrade-precondition: each step ran during
// its call, and dra-voip-node and voip-controller ran the base's images
// before the first step and after the rollback, and HEAD's after each
// upgrade.
func UpgradePrecondition(u Upgrade) g1.Observation {
	var voids []string
	for i, name := range []string{"dra-voip-node", "voip-controller"} {
		if u.Base[i] == u.Head[i] {
			voids = append(voids, fmt.Sprintf("the base's %s image %s is HEAD's", name, u.Base[i]))
		}
	}
	voids = append(voids, u.Before.runs("before the first step", u.Base)...)
	for _, s := range upgradeSteps {
		voids = append(voids, duringCall(u.Calls[s.name], u.Marks, s.name, s.name+"-done")...)
		want := u.Base
		if s.head {
			want = u.Head
		}
		voids = append(voids, u.After[s.name].runs("after the "+s.name, want)...)
	}
	return g1.NewObservation("upgrade-precondition", nil, voids)
}

// runs says why c's Pods of dra-voip-node and voip-controller do not run
// images, theirs in that order.
func (c Cluster) runs(when string, images [2]string) []string {
	var why []string
	want := map[string]string{"dra-voip-node": images[0], "voip-controller": images[1]}
	seen := map[string]int{}
	for _, p := range c.Relays {
		name := p.Labels["app.kubernetes.io/name"]
		if want[name] == "" {
			continue
		}
		seen[name]++
		for _, ct := range p.Spec.Containers {
			if ct.Image != want[name] {
				why = append(why, fmt.Sprintf("%s, %s runs %s, not %s", when, p.Name, ct.Image, want[name]))
			}
		}
	}
	if seen["dra-voip-node"] == 0 || seen["voip-controller"] != 1 {
		why = append(why, fmt.Sprintf("%s, %d dra-voip-node and %d voip-controller Pods", when, seen["dra-voip-node"], seen["voip-controller"]))
	}
	return why
}

// JudgeUpgrade judges the run of test/e2e/g3/upgrade.sh in dir.
func JudgeUpgrade(dir string) ([]g1.Observation, error) {
	u := Upgrade{Calls: map[string]runjson.Run{}, After: map[string]Cluster{}}
	var err error
	if u.Base, err = digests(filepath.Join(dir, "digests-base.txt")); err != nil {
		return nil, err
	}
	if u.Head, err = digests(filepath.Join(dir, "digests.txt")); err != nil {
		return nil, err
	}
	if u.Marks, err = marks(filepath.Join(dir, "marks.tsv")); err != nil {
		return nil, err
	}
	if u.Before, err = readCluster(dir, "before"); err != nil {
		return nil, err
	}
	var media []g1.Observation
	for _, s := range upgradeSteps {
		var call runjson.Run
		if err := readJSON(filepath.Join(dir, "call-"+s.name, "run.json"), &call); err != nil {
			return nil, err
		}
		u.Calls[s.name] = call
		if u.After[s.name], err = readCluster(dir, s.name); err != nil {
			return nil, err
		}
		media = append(media, lossless("upgrade-media-"+s.name, call))
	}
	return append([]g1.Observation{UpgradePrecondition(u)}, media...), nil
}

// digests reads the images of dra-voip-node and voip-controller, the
// first two lines of a file of the digests that upgrade.sh loaded.
func digests(file string) ([2]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return [2]string{}, err
	}
	l := strings.Fields(string(b))
	if len(l) < 2 {
		return [2]string{}, fmt.Errorf("%s: %d images, not dra-voip-node's and voip-controller's", file, len(l))
	}
	return [2]string{l[0], l[1]}, nil
}
