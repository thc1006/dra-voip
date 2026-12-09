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

package g0b

import (
	"fmt"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Item is a G0 baseline item a run runs, with its seed and the SHA-256 of
// the oracle file it runs with.
type Item struct {
	baseline.Item
	Seed         uint64
	OracleSHA256 string
}

// setup is how the inputs of an item's run differ from M01's: its
// Kamailio config and a tone mixed into the callee's play file.
type setup struct {
	kamailio kamailiocfg.Variant
	mix      *playfile.Mix
}

// setupOf returns the setup of item it on t. G0b runs only the self-tests
// that differ from M01 in their setup alone.
func setupOf(it Item, t topology.Topology) (setup, error) {
	if it.CaseID == "selftest" && it.Variant == "4a" {
		m := g0a.SelfTest4aMix(t)
		return setup{mix: &m}, nil
	}
	if v, ok := g0a.SelfTests[it.Variant]; ok && it.CaseID == "selftest" {
		return setup{kamailio: v}, nil
	}
	return setup{}, fmt.Errorf("g0b does not run item %s, variant %q", it.CaseID, it.Variant)
}
