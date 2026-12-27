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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// sliceEvent is a watch event of a ResourceSlice and when jq read it.
type sliceEvent struct {
	At    float64
	Event struct {
		Type   string
		Object resourceapi.ResourceSlice
	}
}

// Quarantined judges o01-precondition of the retirement: the forced stop
// quarantined block.
func Quarantined(block string, l v1alpha1.BlockQuarantineList, err error) g1.Observation {
	var voids []string
	if err != nil {
		voids = append(voids, err.Error())
	} else if !slices.ContainsFunc(l.Items, func(q v1alpha1.BlockQuarantine) bool {
		return q.Spec.Block == block && q.Spec.Reason == "ForcedStop"
	}) {
		voids = append(voids, fmt.Sprintf("the forced stop did not quarantine block %q", block))
	}
	return g1.NewObservation("o01-precondition", nil, voids)
}

// RetiredForGood judges o01-retired: the record marks block retired and its
// node reports it so, and the block's Kamailio set is disabled.
func RetiredForGood(block string, eo v1alpha1.EndpointOwnership, eerr error, sets v1alpha1.SetAuthorityList, serr error) g1.Observation {
	var fails, voids []string
	for _, err := range []error{eerr, serr} {
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	i := slices.IndexFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == block })
	switch {
	case eerr != nil:
	case i < 0:
		voids = append(voids, fmt.Sprintf("the record has no block %q", block))
	default:
		if !eo.Spec.Blocks[i].Retired {
			fails = append(fails, fmt.Sprintf("the record does not mark block %s retired", block))
		}
		if !slices.ContainsFunc(eo.Status.RetiredBlocks, func(b v1alpha1.RetiredBlock) bool { return b.Name == block }) {
			fails = append(fails, fmt.Sprintf("status.retiredBlocks does not name block %s", block))
		}
		id := eo.Spec.Blocks[i].KamailioSetID
		j := slices.IndexFunc(sets.Items, func(s v1alpha1.SetAuthority) bool { return s.Spec.SetID == id })
		switch {
		case serr != nil:
		case j < 0:
			voids = append(voids, fmt.Sprintf("no SetAuthority of set %d", id))
		case !sets.Items[j].Spec.Disabled:
			fails = append(fails, fmt.Sprintf("set %d of block %s is not disabled", id, block))
		}
	}
	return g1.NewObservation("o01-retired", fails, voids)
}

// StaysOut judges o01-not-published: no ResourceSlice had block after
// retired, when the node had taken it out.
func StaysOut(block string, events []sliceEvent, retired time.Time, whole bool, err error) g1.Observation {
	var fails, voids []string
	seen := false
	for _, e := range events {
		if e.Event.Type == "DELETED" || !slices.ContainsFunc(e.Event.Object.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == block }) {
			continue
		}
		seen = true
		if at := seconds(e.At); !retired.IsZero() && at.After(retired) {
			fails = append(fails, fmt.Sprintf("block %s was published at %s, after it was retired at %s", block, at, retired))
		}
	}
	if err != nil {
		voids = append(voids, err.Error())
	}
	if retired.IsZero() {
		voids = append(voids, "the run did not get to the block's retirement")
	}
	if !whole {
		voids = append(voids, "the watch of the ResourceSlices did not run throughout")
	}
	if !seen {
		voids = append(voids, fmt.Sprintf("the watch never saw block %q", block))
	}
	return g1.NewObservation("o01-not-published", fails, voids)
}

// o01Retire judges the run of o01lab.sh's variant retire in dir.
func o01Retire(dir string) []g1.Observation {
	at, merr := marks(filepath.Join(dir, "marks.tsv"))
	var quarantines v1alpha1.BlockQuarantineList
	qerr := readJSON(filepath.Join(dir, "blockquarantines.json"), &quarantines)
	b, berr := os.ReadFile(filepath.Join(dir, "block"))
	block := strings.TrimSpace(string(b))
	pre := Quarantined(block, quarantines, errors.Join(berr, qerr))
	var eo v1alpha1.EndpointOwnership
	eerr := readJSON(filepath.Join(dir, "record-after.json"), &eo)
	var sets v1alpha1.SetAuthorityList
	serr := readJSON(filepath.Join(dir, "call-after-setauthorities.json"), &sets)
	events, werr := readRecords[sliceEvent](dir, "resourceslices-watch.jsonl")
	after, _ := oracleCall(dir, "call-after", "o01-call-after")
	obs := []g1.Observation{guideWorks(dir), RetiredForGood(block, eo, eerr, sets, serr),
		StaysOut(block, events, at["retired"], ran(dir, "resourceslices"), errors.Join(merr, werr)), after,
		throughRelays(dir, "worker-a", map[string]string{"call-after": "claim-w.json"}, at["retired"])}
	return append([]g1.Observation{besideFail(pre, "o01-setup", obs)}, obs...)
}
