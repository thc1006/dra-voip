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
// dra-voip-plan.
//
// Usage: manifests [-blocks N] -node NODE,... -ip IP,... -machine-uuid UUID,...
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// The demo's realm; each worker's block has the ports of the G0a relay.
const realm = "demo"

func main() { os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr)) }

func cli(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nodes := fs.String("node", "", "the workers that own a block each, comma-separated")
	ips := fs.String("ip", "", "the workers' IPv4 addresses on the kind network, in the same order")
	machines := fs.String("machine-uuid", "", "the workers' systemUUIDs, in the same order")
	blocks := fs.Int("blocks", 1, "the blocks of each worker, 1 to 8")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	node, ip, machine := strings.Split(*nodes, ","), strings.Split(*ips, ","), strings.Split(*machines, ",")
	if *nodes == "" || len(ip) != len(node) || len(machine) != len(node) || *blocks < 1 || *blocks > 8 || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: manifests [-blocks N] -node NODE,... -ip IP,... -machine-uuid UUID,...")
		return 2
	}
	var objs []any
	for i := range node {
		eo, err := ownership(node[i], ip[i], machine[i], *blocks, int64(1+i*(*blocks)))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
			return 1
		}
		objs = append(objs, eo)
	}
	if err := write(stdout, objs...); err != nil {
		_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
		return 1
	}
	return 0
}

// ownership is the record of ip with n blocks, owned by node. Block i
// has media ports 20000+256i to 20255+256i, gate and backend ports
// 25001+i and 26001+i (block 0 has the G0a relay's), and Kamailio set
// set+i.
func ownership(node, ip, machine string, n int, set int64) (*v1alpha1.EndpointOwnership, error) {
	listener := func(l endpoint.Listener) v1alpha1.ListenerSpec {
		return v1alpha1.ListenerSpec{Transport: l.Transport, BindIP: l.BindIP.String(), Port: int32(l.Port)}
	}
	var blocks []v1alpha1.BlockEntry
	for i := range int64(n) {
		b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: realm, LocalIP: ip, AdvertisedIP: ip, MediaFirst: 20000 + 256*i, MediaLast: 20255 + 256*i,
			GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: ip, Port: 25001 + i},
			RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001 + i},
			KamailioSetID: set + i, Authority: string(endpoint.AuthorityDRA)})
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
