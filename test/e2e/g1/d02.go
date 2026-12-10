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

package g1

import (
	"encoding/json"
	"path"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
)

// Renamed is what D02's sequential variant measured on the node: the UID
// of the claim ep before it was deleted (Old) and after it was made again
// (New), what the node held once the new claim's relay was Ready, and the
// node's event record.
type Renamed struct {
	Old, New string
	After    Held
	Record   []events.Event
}

// NoInherit judges d02-no-inherit: the old claim was unprepared, and the
// new one got its own CDI ID, spec, config directory and epoch, while
// the old UID is revoked and its spec and config directory are gone.
func NoInherit(r Renamed) Observation {
	c := check{kind: "d02-no-inherit"}
	if r.Old == "" || r.New == "" || r.Old == r.New {
		c.voidf("environment-assumption", "claim ep was %q, then %q: not a new UID", r.Old, r.New)
		return c.done()
	}
	cdi, epoch := map[string]string{}, map[string]string{}
	var unprepared bool
	for i, e := range r.Record {
		if e.Seq != uint64(i+1) {
			c.voidf("observation-requirement", "event %d is missing from the record", i+1)
			return c.done()
		}
		var d struct{ Claim, CDIID, Error, Result, Epoch string }
		if json.Unmarshal(e.Data, &d) != nil || d.Claim != r.Old && d.Claim != r.New {
			continue
		}
		switch {
		case e.Kind == "prepare-result" && d.CDIID != "" && cdi[d.Claim] == "":
			cdi[d.Claim] = d.CDIID
		case e.Kind == "authorize-result" && d.Result == "OK" && epoch[d.Claim] == "":
			epoch[d.Claim] = d.Epoch
		case e.Kind == "unprepare-result" && d.Claim == r.Old && d.Error == "":
			unprepared = true
		}
	}
	if !unprepared || cdi[r.Old] == "" || cdi[r.New] == "" || epoch[r.Old] == "" || epoch[r.New] == "" {
		c.voidf("observation-requirement", "the record lacks an Unprepare of %s, a Prepare or an epoch of each UID: CDI IDs %v, epochs %v",
			r.Old, cdi, epoch)
		return c.done()
	}
	if cdi[r.New] != files.CDIID(r.New) {
		c.fail("claim %s got CDI ID %s, the old claim %s had %s", r.New, cdi[r.New], r.Old, cdi[r.Old])
	}
	if epoch[r.New] == epoch[r.Old] {
		c.fail("claim %s got epoch %s, which the old claim had", r.New, epoch[r.New])
	}
	for _, uid := range []string{r.Old, r.New} {
		spec, config := path.Join(files.CDIDir, files.CDIFileName(uid)), path.Join(files.ClaimsDir, uid, files.EndpointName)
		if _, ok := r.After.Files[spec]; ok != (uid == r.New) {
			c.fail("spec %s is there: %v", spec, ok)
		}
		if _, ok := r.After.Files[config]; ok != (uid == r.New) {
			c.fail("%s is there: %v", config, ok)
		}
	}
	if _, ok := r.After.Revoked[r.Old]; !ok {
		c.fail("the old claim %s is not in claims.revoked", r.Old)
	}
	return c.done()
}
