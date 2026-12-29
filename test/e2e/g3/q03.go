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
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	// q03Span is how long each UA of the 120 s call must be seen sending.
	q03Span = 110 * time.Second
	// q03Silence is the shortest longest gap in RTP that shows VAD worked.
	q03Silence = time.Second
)

// Q03 judges the gaps between the packets of a call whose UAs are silent
// with VAD on, as g0run send-gaps lists them. q03-gap holds when neither
// UA left relay-1 without RTP and RTCP for the quiet window. It is void
// when a UA was not seen for q03Span, or its RTP had no gap of q03Silence,
// as with VAD off.
func Q03(dir string) ([]g1.Observation, error) {
	var out struct{ Gaps []faults.Gap }
	if err := readJSON(filepath.Join(dir, "gaps.json"), &out); err != nil {
		return nil, err
	}
	var fails, voids []string
	for _, name := range []string{"ua-a", "ua-b"} {
		u, err := topology.G0b().UA(name)
		if err != nil {
			return nil, err
		}
		all, rtp := gapOf(out.Gaps, u.IP, "all"), gapOf(out.Gaps, u.IP, "rtp")
		if all.Longest() >= quietWindow {
			fails = append(fails, fmt.Sprintf("%s sent nothing for %s, from %s", name, all.Longest(), all.From))
		}
		if seen := all.Last.Sub(all.First); seen < q03Span {
			voids = append(voids, fmt.Sprintf("%s was seen sending for %s, not %s", name, seen, q03Span))
		}
		if rtp.Longest() < q03Silence {
			voids = append(voids, fmt.Sprintf("%s's longest gap in RTP was %s, so VAD did not stop it", name, rtp.Longest()))
		}
	}
	return []g1.Observation{g1.NewObservation("q03-gap", fails, voids)}, nil
}

// gapOf is the gap of kind of src's packets, a zero one when none came.
func gapOf(gaps []faults.Gap, src netip.Addr, kind string) faults.Gap {
	i := slices.IndexFunc(gaps, func(g faults.Gap) bool { return g.Src == src && g.Kind == kind })
	if i < 0 {
		return faults.Gap{}
	}
	return gaps[i]
}
