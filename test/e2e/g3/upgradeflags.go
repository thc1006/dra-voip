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

const upgradeOffers = "upgrade-offer-flags"

// offerFlags judges upgrade-offer-flags of a run of upgradelab.sh in dir:
// at each step Kamailio's flags for offers and answers have strict-source
// when the chart's kamailio.strictSource is true, and not when it is false.
// It is void when the variant strict-source, dir's name, did not have the
// value off, on, off and on.
func offerFlags(dir string) g1.Observation {
	var fails, voids []string
	var strict bool
	var unread error
	for i, step := range []string{"before", "upgrade", "rollback", "upgrade-2", "relay-4"} {
		if step != "relay-4" { // which has upgrade-2's values
			if strict, unread = strictValue(dir, step); unread != nil {
				voids = append(voids, unread.Error())
			} else if filepath.Base(dir) == "strict-source" && strict != (i%2 == 1) {
				voids = append(voids, fmt.Sprintf("kamailio.strictSource is %v at %s, not as the variant sets it", strict, step))
			}
		}
		if sent, err := strictOffered(dir, step); err != nil {
			voids = append(voids, err.Error())
		} else if unread == nil && sent != strict {
			fails = append(fails, fmt.Sprintf("at %s kamailio.strictSource is %v, and strict-source in Kamailio's flags %v", step, strict, sent))
		}
	}
	return g1.NewObservation(upgradeOffers, fails, voids)
}

// strictValue returns the chart's kamailio.strictSource at step.
func strictValue(dir, step string) (bool, error) {
	file := filepath.Join(dir, "values-"+step+".json")
	var v struct{ Kamailio struct{ StrictSource *bool } }
	if err := readJSON(file, &v); err != nil {
		return false, err
	}
	if v.Kamailio.StrictSource == nil {
		return false, fmt.Errorf("%s has no kamailio.strictSource", file)
	}
	return *v.Kamailio.StrictSource, nil
}

// strictOffered reports whether Kamailio's flags at step have strict-source.
// g2.cfg sets replace-origin in all of them.
func strictOffered(dir, step string) (bool, error) {
	file := filepath.Join(dir, "media-"+step, "offer-flags.txt")
	b, err := os.ReadFile(file)
	if err != nil {
		return false, err
	}
	_, value, _ := strings.Cut(string(b), "value: ")
	value, _, whole := strings.Cut(value, "\n")
	flags := strings.Fields(value)
	if !whole || !slices.Contains(flags, "replace-origin") {
		return false, fmt.Errorf("%s has no whole offer flags", file)
	}
	return slices.Contains(flags, "strict-source"), nil
}
