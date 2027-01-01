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
	"maps"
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

// RetiredForGood judges o01-retired: the record marks block retired, its
// node reports it so and not as clean, and the block's Kamailio set is
// disabled.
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
		if r := slices.IndexFunc(eo.Status.RetiredBlocks, func(b v1alpha1.RetiredBlock) bool { return b.Name == block }); r < 0 {
			fails = append(fails, fmt.Sprintf("status.retiredBlocks does not name block %s", block))
		} else if eo.Status.RetiredBlocks[r].Clean {
			fails = append(fails, fmt.Sprintf("status.retiredBlocks says that block %s was retired clean", block))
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

// NewBlock judges o01-new-block: claim, relay-w's, has not the retired block
// but one of the record that is not retired.
func NewBlock(block string, claim resourceapi.ResourceClaim, cerr error, eo v1alpha1.EndpointOwnership, eerr error) g1.Observation {
	if cerr != nil {
		return g1.NewObservation("o01-new-block", nil, []string{cerr.Error()})
	}
	if claim.Status.Allocation == nil || len(claim.Status.Allocation.Devices.Results) == 0 {
		return g1.NewObservation("o01-new-block", nil, []string{"relay-w's claim has no block"})
	}
	name := claim.Status.Allocation.Devices.Results[0].Device
	var fails, voids []string
	switch {
	case name == block:
		fails = append(fails, fmt.Sprintf("relay-w has the retired block %s", name))
	case eerr != nil:
		voids = append(voids, eerr.Error())
	case !slices.ContainsFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == name && !b.Retired }):
		fails = append(fails, fmt.Sprintf("relay-w's block %s is retired or not in the record", name))
	}
	return g1.NewObservation("o01-new-block", fails, voids)
}

// StaysOut judges o01-not-published: the watch saw block leave the
// ResourceSlice by retired, and no ResourceSlice had it after that.
func StaysOut(block string, events []sliceEvent, retired time.Time, whole bool, err error) g1.Observation {
	var fails, voids []string
	seen := false
	there := map[string]bool{} // by the name of the slice
	for _, e := range events {
		at := seconds(e.At)
		published := e.Event.Type != "DELETED" && slices.ContainsFunc(e.Event.Object.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == block })
		if !at.After(retired) {
			there[e.Event.Object.Name] = published
		}
		if !published {
			continue
		}
		seen = true
		if !retired.IsZero() && at.After(retired) {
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
	if slices.Contains(slices.Collect(maps.Values(there)), true) {
		voids = append(voids, fmt.Sprintf("the watch did not see block %q leave before its retirement was marked", block))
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
	obs := retirement(dir, block, at, merr)
	return append([]g1.Observation{besideFail(pre, "o01-setup", obs)}, obs...)
}

// retirement judges that the run in dir, with its marks at, followed the guide,
// retired block for good and called through relay-w on another.
func retirement(dir, block string, at map[string]time.Time, merr error) []g1.Observation {
	var eo v1alpha1.EndpointOwnership
	eerr := readJSON(filepath.Join(dir, "record-after.json"), &eo)
	var sets v1alpha1.SetAuthorityList
	serr := readJSON(filepath.Join(dir, "call-after-setauthorities.json"), &sets)
	events, werr := readRecords[sliceEvent](dir, "resourceslices-watch.jsonl")
	after, _ := oracleCall(dir, "call-after", "o01-call-after")
	var claim resourceapi.ResourceClaim
	cerr := readJSON(filepath.Join(dir, "claim-w.json"), &claim)
	return []g1.Observation{guideWorks(dir), RetiredForGood(block, eo, eerr, sets, serr),
		StaysOut(block, events, at["retired"], ran(dir, "resourceslices"), errors.Join(merr, werr)), after,
		NewBlock(block, claim, cerr, eo, eerr),
		throughRelays(dir, "worker-a", map[string]string{"call-after": "claim-w.json"}, at["retired"])}
}
