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

package g2

import (
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// SharedRelay is one of M03's two relays on one worker: its Pod and
// claim, its block and the block's local address, the processes of its
// container listed before and after the scans, and why its gate's journal
// has no ok reply to its offer, if it has none.
type SharedRelay struct {
	Pod           corev1.Pod
	Claim         resourceapi.ResourceClaim
	Block         v1alpha1.BlockEntry
	LocalIP       string
	Before, After []Process
	NoOffer       string
}

// Scan is a listing of a worker's sockets and the exit status of ss.
type Scan struct {
	Sockets []Socket
	RC      int
}

// Shared is what M03's run left: its two relays and the scans of their
// worker by name, idle before the offers and offers while they are open.
type Shared struct {
	Relays [2]SharedRelay
	Scans  map[string]Scan
}

// m03Scans are the scans M03 judges.
var m03Scans = []string{"idle", "offers"}

// procs returns the processes of r listed both before and after the
// scans, by PID: a readiness probe comes and goes in between.
func (r SharedRelay) procs() map[int]string {
	m := map[int]string{}
	for _, p := range r.Before {
		if slices.Contains(r.After, p) {
			m[p.PID] = p.Comm
		}
	}
	return m
}

// held returns the sockets of s that a process of r named comm holds.
func (r SharedRelay) held(s Scan, comm string) []Socket {
	procs := r.procs()
	var out []Socket
	for _, k := range s.Sockets {
		if slices.ContainsFunc(k.Holders, func(p Process) bool { return procs[p.PID] == comm }) {
			out = append(out, k)
		}
	}
	return out
}

// inMedia reports whether k is a UDP socket on r's media ports.
func (r SharedRelay) inMedia(k Socket) bool {
	host, port := k.hostPort(k.Local)
	return k.Netid == "udp" && host == r.LocalIP && int64(port) >= r.Block.MediaFirst && int64(port) <= r.Block.MediaLast
}

// SharedPlacement judges m03-precondition: both relays are Ready on one
// node, each with one device of its own and its block.
func SharedPlacement(s Shared) g1.Observation {
	var voids []string
	a, b := s.Relays[0], s.Relays[1]
	for _, r := range s.Relays {
		if !podReady(r.Pod) {
			voids = append(voids, fmt.Sprintf("%s is not Ready", r.Pod.Name))
		}
		if _, d := claimDevice(r.Claim); d == "" {
			voids = append(voids, fmt.Sprintf("claim %s has not one device", r.Claim.Name))
		}
		if r.Block.Name == "" {
			voids = append(voids, fmt.Sprintf("no block of %s's claim", r.Pod.Name))
		}
	}
	if a.Pod.Spec.NodeName == "" || a.Pod.Spec.NodeName != b.Pod.Spec.NodeName {
		voids = append(voids, fmt.Sprintf("the relays run on nodes %q and %q, not on one", a.Pod.Spec.NodeName, b.Pod.Spec.NodeName))
	}
	if a.Block.Name != "" && a.Block.Name == b.Block.Name {
		voids = append(voids, fmt.Sprintf("both relays have block %s", a.Block.Name))
	}
	_, da := claimDevice(a.Claim)
	if _, db := claimDevice(b.Claim); da != "" && da == db {
		voids = append(voids, fmt.Sprintf("both claims have device %s", da))
	}
	return g1.NewObservation("m03-precondition", nil, voids)
}

// SharedScans judges m03-scan: each scan ran, saw each relay's
// RTPengine, and with the offers open its media sockets; each relay ran
// one voip-relay and one RTPengine throughout.
func SharedScans(s Shared) g1.Observation {
	var voids []string
	for _, r := range s.Relays {
		var comms []string
		for _, c := range r.procs() {
			comms = append(comms, c)
		}
		if slices.Sort(comms); !slices.Equal(comms, []string{"rtpengine", "voip-relay"}) {
			voids = append(voids, fmt.Sprintf("%s ran %q before and after the scans, not one rtpengine and one voip-relay", r.Pod.Name, comms))
		}
		if r.NoOffer != "" {
			voids = append(voids, fmt.Sprintf("%s's offer: %s", r.Pod.Name, r.NoOffer))
		}
	}
	for _, name := range m03Scans {
		sc, ok := s.Scans[name]
		if !ok || sc.RC != 0 {
			voids = append(voids, fmt.Sprintf("scan %s did not run or ss exited %d", name, sc.RC))
			continue
		}
		for _, r := range s.Relays {
			held := r.held(sc, "rtpengine")
			if len(held) == 0 {
				voids = append(voids, fmt.Sprintf("scan %s shows no socket of %s's rtpengine", name, r.Pod.Name))
			}
			if name == "offers" && !slices.ContainsFunc(held, r.inMedia) {
				voids = append(voids, fmt.Sprintf("scan offers shows no media socket of %s", r.Pod.Name))
			}
		}
	}
	return g1.NewObservation("m03-scan", nil, voids)
}
