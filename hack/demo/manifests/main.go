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
// -media-ports fixes the drawn blocks' width. With -baseline, B01's
// baseline build grants the blocks, not DRA.
//
// Usage: manifests [-blocks N] [-seed S [-media-ports N]] [-baseline] [-sets] -node NODE,... -ip IP,... -machine-uuid UUID,...
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/hack/demo/inventory"
	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

func main() { os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr)) }

func cli(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nodes := fs.String("node", "", "the workers that own a block each, comma-separated")
	ips := fs.String("ip", "", "the workers' IPv4 addresses on the kind network, in the same order")
	machines := fs.String("machine-uuid", "", "the workers' systemUUIDs, in the same order")
	blocks := fs.Int("blocks", 1, "the blocks of each worker, 1 to 8")
	seed := fs.Uint64("seed", 0, "draw the blocks' ports and Kamailio sets from this seed; 0 keeps the fixed ones")
	ports := fs.Int64("media-ports", 0, "with -seed, the media ports of each block, a multiple of 4 up to 3072; 0 draws them")
	baseline := fs.Bool("baseline", false, "the baseline build grants the blocks")
	sets := fs.Bool("sets", false, "print the SetAuthority of each block's set, not the EndpointOwnerships")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	node, ip, machine := strings.Split(*nodes, ","), strings.Split(*ips, ","), strings.Split(*machines, ",")
	if *nodes == "" || len(ip) != len(node) || len(machine) != len(node) || *blocks < 1 || *blocks > 8 || fs.NArg() > 0 ||
		*ports < 0 || *ports > 3072 || *ports%4 != 0 || *ports > 0 && *seed == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: manifests [-blocks N] [-seed S [-media-ports N]] [-baseline] [-sets] -node NODE,... -ip IP,... -machine-uuid UUID,...")
		return 2
	}
	auth := endpoint.AuthorityDRA
	if *baseline {
		auth = endpoint.AuthorityBaseline
	}
	eos, err := inventory.Ownerships(node, ip, machine, *blocks, *seed, *ports, auth, time.Now())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
		return 1
	}
	var objs []any
	for _, eo := range eos {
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
	err = inventory.Write(stdout, objs...)
	if err == nil && *seed != 0 {
		_, err = fmt.Fprintf(stdout, "# seed %d\n", *seed)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
		return 1
	}
	return 0
}
