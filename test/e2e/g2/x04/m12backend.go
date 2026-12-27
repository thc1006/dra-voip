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
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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
// there before the first request of another epoch; the rest is C's, and
// must be a ping, a list or of call. What the capture lacks voids it, and
// so does one without call's offer and delete: the replay came between
// them, on the one connection the gate keeps. Without call it is void, but
// a request of rs or of a second call of C still fails it.
func backendClean(dir, block, call, oldEpoch string, rs []replay) g1.Observation {
	reqs, errs := backendRequests(dir, block)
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
		handedOver = handedOver || !old && m.Cookie != "ping"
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

// backendRequests returns the NG messages to block's backend port that
// worker-a's capture has, by time, and an error for each part it lacks.
func backendRequests(dir, block string) (reqs []ngstream.Message, errs []error) {
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return nil, []error{err}
	}
	b, err := g2.BlockOf(eos.Items, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block}})
	if err != nil {
		return nil, []error{err}
	}
	segs, cut, err := capture.ReadTCP(filepath.Join(dir, "capture", "relay-worker-a.pcap"))
	if err != nil {
		return nil, []error{err}
	}
	if cut {
		errs = append(errs, errors.New("the capture of worker-a is cut inside a record"))
	}
	segs = slices.DeleteFunc(segs, func(s capture.TCP) bool { return s.Dst.Port() != uint16(b.RelayBackend.Port) })
	var ends []netip.AddrPort
	for _, s := range segs {
		if !slices.Contains(ends, s.Src) {
			ends = append(ends, s.Src)
		}
	}
	for _, src := range ends {
		segs := slices.DeleteFunc(slices.Clone(segs), func(s capture.TCP) bool { return s.Src != src })
		for len(segs) > 0 {
			// Split leaves out a segment from before the connection's start,
			// so what comes after an error is read on its own.
			n := sort.Search(len(segs), func(i int) bool { _, err := ngstream.Split(segs[:i+1], backendCookie); return err != nil })
			if n < len(segs) {
				_, err := ngstream.Split(segs[:n+1], backendCookie)
				errs = append(errs, err)
			}
			dirs, _ := ngstream.Split(segs[:n], backendCookie)
			for _, d := range dirs {
				if d.Skipped > 0 || d.Cut > 0 {
					errs = append(errs, fmt.Errorf("%d bytes from %v to %v are of no NG message", d.Skipped+d.Cut, d.Src, d.Dst))
				}
				reqs = append(reqs, d.Messages...)
			}
			segs = segs[n:]
		}
	}
	slices.SortStableFunc(reqs, func(a, b ngstream.Message) int { return a.At.Compare(b.At) })
	return reqs, errs
}
