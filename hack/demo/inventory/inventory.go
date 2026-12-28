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

// Package inventory draws the demo's inventory: the EndpointOwnership of
// each worker, with fixed blocks or blocks drawn from a seed.
package inventory

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// The demo's realm.
const realm = "demo"

// gatePorts is where drawn gate ports start; drawn media ports stay below.
const gatePorts = 16384

// heldPorts are UDP ports a lab node holds on every address, in order:
// LLMNR, flannel's VXLAN and the clock probe's responder.
var heldPorts = []int64{5355, 8472, 9500}

// Ownerships returns the EndpointOwnership of each worker nodes[i], at
// ips[i] on the machine machines[i], with n blocks: the fixed ones, or
// with a seed that is not 0 blocks drawn from it, of ports media ports
// each when ports is not 0. auth grants the blocks, and each owner entry
// is at at.
func Ownerships(nodes, ips, machines []string, n int, seed uint64, ports int64, auth endpoint.Authority, at time.Time) ([]*v1alpha1.EndpointOwnership, error) {
	slots := fixed(len(nodes), n)
	if seed != 0 {
		slots = drawn(rand.New(rand.NewPCG(seed, 0)), len(nodes), n, ports)
		for _, s := range slices.Concat(slots...) {
			if s.last >= gatePorts {
				return nil, fmt.Errorf("media ports %d to %d reach the gate ports from %d", s.first, s.last, gatePorts)
			}
		}
	}
	var eos []*v1alpha1.EndpointOwnership
	for i := range nodes {
		eo, err := ownership(nodes[i], ips[i], machines[i], slots[i], auth, at)
		if err != nil {
			return nil, err
		}
		eos = append(eos, eo)
	}
	return eos, nil
}

// slot is the media ports, gate and backend ports and Kamailio set of a
// block.
type slot struct{ first, last, gate, backend, set int64 }

// fixed returns n slots for each of workers. Block i of worker w has
// media ports 20000+256i to 20255+256i, gate and backend ports 25001+i
// and 26001+i (block 0 has the G0a relay's), and Kamailio set 1+wn+i.
func fixed(workers, n int) [][]slot {
	slots := make([][]slot, workers)
	for w := range slots {
		for i := range int64(n) {
			slots[w] = append(slots[w], slot{20000 + 256*i, 20255 + 256*i, 25001 + i, 26001 + i, int64(1+w*n) + i})
		}
	}
	return slots
}

// drawn returns n slots for each of workers, drawn from r below the
// NodePort range: media blocks of 64 to 512 ports, or of ports when not 0,
// from port 1024, gate ports from 16384 and backend ports from 27000, each
// a random step past the one before, and Kamailio sets from 1000, more
// than 100 apart as D10's overlap entry takes set+100. SkipHeld moves the
// media blocks.
func drawn(r *rand.Rand, workers, n int, ports int64) [][]slot {
	set, stride := 1000+r.Int64N(1_000_000), 101+r.Int64N(10_000)
	slots := make([][]slot, workers)
	for w := range slots {
		first, gate, backend := 1024+2*r.Int64N(1024), gatePorts+r.Int64N(1024), 27000+r.Int64N(1024)
		for range n {
			// Drawn also with ports, so the seed's other values stay the same.
			width := 4 * (16 + r.Int64N(113))
			if ports > 0 {
				width = ports
			}
			first = SkipHeld(first, width)
			last := first + width - 1
			slots[w] = append(slots[w], slot{first, last, gate, backend, set})
			first, gate, backend, set = last+1+2*r.Int64N(256), gate+1+r.Int64N(64), backend+1+r.Int64N(64), set+stride
		}
	}
	return slots
}

// SkipHeld returns where a block of width media ports starts, from first
// on: past each of heldPorts it would cover, at the next even port.
func SkipHeld(first, width int64) int64 {
	for _, p := range heldPorts {
		if first <= p && p < first+width {
			first = p + 2 - p%2
		}
	}
	return first
}

// ownership is the record of ip with a block of auth in each slot, owned
// by node since at.
func ownership(node, ip, machine string, slots []slot, auth endpoint.Authority, at time.Time) (*v1alpha1.EndpointOwnership, error) {
	listener := func(l endpoint.Listener) v1alpha1.ListenerSpec {
		return v1alpha1.ListenerSpec{Transport: l.Transport, BindIP: l.BindIP.String(), Port: int32(l.Port)}
	}
	var blocks []v1alpha1.BlockEntry
	for _, s := range slots {
		b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: realm, LocalIP: ip, AdvertisedIP: ip, MediaFirst: s.first, MediaLast: s.last,
			GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: ip, Port: s.gate},
			RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: s.backend},
			KamailioSetID: s.set, Authority: string(auth)})
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, v1alpha1.BlockEntry{Name: endpoint.DeviceName(b), AdvertisedIP: ip, MediaFirst: int64(b.MediaFirst),
			MediaLast: int64(b.MediaLast), GateIngress: listener(b.GateIngress), RelayBackend: listener(b.RelayBackend),
			KamailioSetID: b.KamailioSetID, Authority: string(b.Authority)})
	}
	return &v1alpha1.EndpointOwnership{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.SchemeGroupVersion.String(), Kind: "EndpointOwnership"},
		ObjectMeta: metav1.ObjectMeta{Name: realm + "." + ip, Finalizers: []string{plan.Finalizer}},
		Spec: v1alpha1.EndpointOwnershipSpec{Realm: realm, LocalIP: ip, IPFamily: "IPv4", Blocks: blocks,
			Owners: []v1alpha1.Owner{{MachineUUID: machine, NodeName: node, Incarnation: 1, Reason: "enroll",
				At: at.UTC().Format(time.RFC3339Nano)}}},
	}, nil
}

// Write writes objs to w as YAML documents, each after a line ---.
func Write(w io.Writer, objs ...any) error {
	var errs []error
	for _, o := range objs {
		b, err := yaml.Marshal(o)
		if err == nil {
			_, err = fmt.Fprintf(w, "---\n%s", b)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
