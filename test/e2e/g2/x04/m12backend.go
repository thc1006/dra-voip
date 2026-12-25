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
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// backendCookie is the form of the cookies RTPengine gets: the gate's,
// after the ping that the relay sends on the same connection first.
var backendCookie = regexp.MustCompile(`^(ping|[0-9a-f]{32}-[0-9]+)$`)

// backendClean judges m12-backend-clean on what came to block's backend
// port on worker-a. A's gate, whose cookies start with oldEpoch, sent
// there before the handover; anything else is C's, and must be a ping, a
// list or of call. A capture with holes voids it, and so does one without
// call's offer and delete: the replay came between them, on the one
// connection the gate keeps.
func backendClean(dir, block, call, oldEpoch string) g1.Observation {
	reqs, err := backendRequests(dir, block)
	if err != nil {
		return g1.NewObservation("m12-backend-clean", nil, []string{fmt.Sprintf("the backend is not judged: %v", g0a.MaskText(dir, err.Error()))})
	}
	_, voids := captureHoles(dir, "relay-worker-a", capture.Stats{})
	var fails, seen []string
	for _, m := range reqs {
		cmd, _ := m.Value["command"].(string)
		switch {
		case strings.HasPrefix(m.Cookie, oldEpoch+"-"), cmd == "ping", cmd == "list":
		case m.Value["call-id"] == call:
			seen = append(seen, cmd)
		default:
			fails = append(fails, fmt.Sprintf("RTPengine got %q of call %v under cookie %s", cmd, m.Value["call-id"], m.Cookie))
		}
	}
	for _, cmd := range []string{"offer", "delete"} {
		if !slices.Contains(seen, cmd) {
			voids = append(voids, fmt.Sprintf("the capture has no %s of call %s to RTPengine", cmd, call))
		}
	}
	return g1.NewObservation("m12-backend-clean", fails, voids)
}

// backendRequests returns the NG messages to block's backend port in
// worker-a's capture, or an error if any byte there is of none.
func backendRequests(dir, block string) ([]ngstream.Message, error) {
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return nil, err
	}
	b, err := g2.BlockOf(eos.Items, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block}})
	if err != nil {
		return nil, err
	}
	segs, cut, err := capture.ReadTCP(filepath.Join(dir, "capture", "relay-worker-a.pcap"))
	if err == nil && cut {
		err = errors.New("the capture of worker-a is cut inside a record")
	}
	if err != nil {
		return nil, err
	}
	segs = slices.DeleteFunc(segs, func(s capture.TCP) bool { return s.Dst.Port() != uint16(b.RelayBackend.Port) })
	dirs, err := ngstream.Split(segs, backendCookie)
	if err != nil {
		return nil, err
	}
	var reqs []ngstream.Message
	for _, d := range dirs {
		if d.Skipped > 0 || d.Cut > 0 {
			return nil, fmt.Errorf("%d bytes from %v to %v are of no NG message", d.Skipped+d.Cut, d.Src, d.Dst)
		}
		reqs = append(reqs, d.Messages...)
	}
	return reqs, nil
}
