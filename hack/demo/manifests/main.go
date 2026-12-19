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

// Command manifests prints the demo's EndpointOwnerships, one for each
// worker, for kubectl apply. It is for the demo only and stands in for
// dra-voip-plan. With -seed, the blocks' ports and Kamailio sets are drawn
// from the seed, which the last line of the output names. With -sets it
// prints the SetAuthority of each block's set in their place, which a
// cluster of witness source kamailio needs before the records.
// -media-ports fixes the drawn blocks' width.
//
// Usage: manifests [-blocks N] [-seed S [-media-ports N]] [-sets] -node NODE,... -ip IP,... -machine-uuid UUID,...
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// The demo's realm.
const realm = "demo"

func main() { os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr)) }

func cli(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nodes := fs.String("node", "", "the workers that own a block each, comma-separated")
	ips := fs.String("ip", "", "the workers' IPv4 addresses on the kind network, in the same order")
	machines := fs.String("machine-uuid", "", "the workers' systemUUIDs, in the same order")
	blocks := fs.Int("blocks", 1, "the blocks of each worker, 1 to 8")
	seed := fs.Uint64("seed", 0, "draw the blocks' ports and Kamailio sets from this seed; 0 keeps the fixed ones")
	ports := fs.Int64("media-ports", 0, "with -seed, the media ports of each block, a multiple of 4 up to 512; 0 draws them")
	sets := fs.Bool("sets", false, "print the SetAuthority of each block's set, not the EndpointOwnerships")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	node, ip, machine := strings.Split(*nodes, ","), strings.Split(*ips, ","), strings.Split(*machines, ",")
	if *nodes == "" || len(ip) != len(node) || len(machine) != len(node) || *blocks < 1 || *blocks > 8 || fs.NArg() > 0 ||
		*ports < 0 || *ports > 512 || *ports%4 != 0 || *ports > 0 && *seed == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: manifests [-blocks N] [-seed S [-media-ports N]] [-sets] -node NODE,... -ip IP,... -machine-uuid UUID,...")
		return 2
	}
	slots := fixed(len(node), *blocks)
	if *seed != 0 {
		slots = drawn(rand.New(rand.NewPCG(*seed, 0)), len(node), *blocks, *ports)
	}
	var objs []any
	for i := range node {
		eo, err := ownership(node[i], ip[i], machine[i], slots[i])
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
			return 1
		}
		if !*sets {
			objs = append(objs, eo)
			continue
		}
		for _, b := range eo.Spec.Blocks {
			sa := plan.NewSet(b)
			sa.TypeMeta = metav1.TypeMeta{APIVersion: v1alpha1.SchemeGroupVersion.String(), Kind: "SetAuthority"}
			objs = append(objs, sa)
		}
	}
	err := write(stdout, objs...)
	if err == nil && *seed != 0 {
		_, err = fmt.Fprintf(stdout, "# seed %d\n", *seed)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
		return 1
	}
	return 0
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
// than 100 apart as D10's overlap entry takes set+100.
func drawn(r *rand.Rand, workers, n int, ports int64) [][]slot {
	set, stride := 1000+r.Int64N(1_000_000), 101+r.Int64N(10_000)
	slots := make([][]slot, workers)
	for w := range slots {
		first, gate, backend := 1024+2*r.Int64N(1024), 16384+r.Int64N(1024), 27000+r.Int64N(1024)
		for range n {
			// Drawn also with ports, so the seed's other values stay the same.
			last := first + 4*(16+r.Int64N(113)) - 1
			if ports > 0 {
				last = first + ports - 1
			}
			slots[w] = append(slots[w], slot{first, last, gate, backend, set})
			first, gate, backend, set = last+1+2*r.Int64N(256), gate+1+r.Int64N(64), backend+1+r.Int64N(64), set+stride
		}
	}
	return slots
}

// ownership is the record of ip with a block in each slot, owned by node.
func ownership(node, ip, machine string, slots []slot) (*v1alpha1.EndpointOwnership, error) {
	listener := func(l endpoint.Listener) v1alpha1.ListenerSpec {
		return v1alpha1.ListenerSpec{Transport: l.Transport, BindIP: l.BindIP.String(), Port: int32(l.Port)}
	}
	var blocks []v1alpha1.BlockEntry
	for _, s := range slots {
		b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: realm, LocalIP: ip, AdvertisedIP: ip, MediaFirst: s.first, MediaLast: s.last,
			GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: ip, Port: s.gate},
			RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: s.backend},
			KamailioSetID: s.set, Authority: string(endpoint.AuthorityDRA)})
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
				At: time.Now().UTC().Format(time.RFC3339Nano)}}},
	}, nil
}

func write(w io.Writer, objs ...any) error {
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
