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
	"slices"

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

// setup is how an item's run differs from M01's: its Kamailio config, a
// tone mixed into the callee's play file, the environment of the callee's
// wrapper, whether the callee records and whether its wrapper kills it.
type setup struct {
	kamailio  kamailiocfg.Variant
	mix       *playfile.Mix
	calleeEnv map[string]string
	noAutoRec bool
	killed    bool
}

// setupOf returns the setup of item it of call c on t, none for the smoke
// M01. G0b runs only the items that differ from M01 in their setup alone.
func setupOf(it *Item, t topology.Topology, c g0a.Call) (setup, error) {
	switch {
	case it == nil:
		return setup{}, nil
	case it.CaseID == "T6" && it.Variant == "no-auto-rec":
		return setup{noAutoRec: true}, nil
	case it.CaseID == "T6" && it.Variant == "kill":
		return setup{calleeEnv: g0a.KillEnv(c), killed: true}, nil
	case it.CaseID == "T8" && it.Variant == "1.5s":
		return setup{calleeEnv: g0a.PauseEnv(c)}, nil
	}
	if it.CaseID == "selftest" && it.Variant == "4a" {
		m := g0a.SelfTest4aMix(t)
		return setup{mix: &m}, nil
	}
	if v, ok := g0a.SelfTests[it.Variant]; ok && it.CaseID == "selftest" {
		return setup{kamailio: v}, nil
	}
	return setup{}, fmt.Errorf("g0b does not run item %s, variant %q", it.CaseID, it.Variant)
}

// uaArgs returns pjsua's argv of the caller and the callee of call c on t
// with setup su.
func uaArgs(t topology.Topology, c g0a.Call, su setup) (caller, callee []string, err error) {
	if callee, err = g0a.CalleeArgs(t, c); err != nil {
		return nil, nil, err
	}
	caller, _ = g0a.CallerArgs(t, c)
	if su.noAutoRec {
		callee = slices.DeleteFunc(callee, func(a string) bool { return a == "--auto-rec" })
	}
	return caller, callee, nil
}
