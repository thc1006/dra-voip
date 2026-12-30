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

package x04

import (
	"fmt"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// backendClean judges m12-backend-clean on what came to block's backend
// port on worker-a. A's gate, whose cookies start with oldEpoch, sent
// there before the first request of another epoch; the rest is C's, and
// must be a ping, a list or of call. What the capture lacks voids it, and
// so does one without call's offer and delete: the replay came between
// them, on the one connection the gate keeps. Without call it is void, but
// a request of rs or of a second call of C still fails it.
func backendClean(dir, block, call, oldEpoch string, rs []replay) g1.Observation {
	reqs, errs := g2.BackendRequests(dir, block)
	_, voids := g2.CaptureHoles(dir, "relay-worker-a", capture.Stats{})
	for _, err := range errs {
		voids = append(voids, fmt.Sprintf("the backend is not judged whole: %v", g0a.MaskText(dir, err.Error())))
	}
	if call == "" {
		voids = append(voids, noCall)
		var ids []string
		for _, m := range reqs {
			if id, _ := m.Value["call-id"].(string); !strings.HasPrefix(m.Cookie, oldEpoch+"-") {
				ids = append(ids, id)
			}
		}
		call = notReplayed(ids, rs)
	}
	var fails, seen []string
	handedOver := false
	for _, m := range reqs {
		cmd, _ := m.Value["command"].(string)
		old := strings.HasPrefix(m.Cookie, oldEpoch+"-")
		handedOver = handedOver || !old && ngstream.GateCookie.MatchString(m.Cookie)
		switch {
		case old && !handedOver, !old && (cmd == "ping" || cmd == "list"):
		case !old && m.Value["call-id"] == call:
			seen = append(seen, cmd)
		default:
			fails = append(fails, fmt.Sprintf("RTPengine got %q of call %v under cookie %s", cmd, m.Value["call-id"], m.Cookie))
		}
	}
	for _, cmd := range []string{"offer", "delete"} {
		if call != "" && !slices.Contains(seen, cmd) {
			voids = append(voids, fmt.Sprintf("the capture has no %s of call %s to RTPengine", cmd, call))
		}
	}
	return g1.NewObservation("m12-backend-clean", fails, voids)
}
