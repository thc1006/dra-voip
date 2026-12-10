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

// Command nftrules prints the nft batch that installs table inet dravoip
// on the kind node NODE: for each block that is not retired in the
// EndpointOwnerships that NODE owns, read as YAML from stdin, the counter
// media-<device name> and the rule that counts the packets to its media
// ports. Rerunning it keeps the counters' values.
//
// Usage: nftrules -node NODE <manifests.yaml
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/util/yaml"

	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

func main() {
	node := flag.String("node", "", "the node whose blocks are counted")
	flag.Parse()
	if *node == "" || flag.NArg() > 0 {
		_, _ = fmt.Fprintln(os.Stderr, "usage: nftrules -node NODE <manifests.yaml")
		os.Exit(2)
	}
	if err := rules(os.Stdout, os.Stdin, *node); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "nftrules: %v\n", err)
		os.Exit(1)
	}
}

// rules writes the batch for the EndpointOwnerships in r whose last owner
// is node. An add of a counter that exists does nothing, and only our
// chain is flushed.
func rules(w io.Writer, r io.Reader, node string) error {
	var counters, lines []string
	d := yaml.NewYAMLOrJSONDecoder(r, 4096)
	for {
		var raw json.RawMessage
		err := d.Decode(&raw)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var eo v1alpha1.EndpointOwnership
		if err := json.Unmarshal(raw, &eo); err != nil {
			return err
		}
		if o := eo.Spec.Owners; eo.Kind != "EndpointOwnership" || len(o) == 0 || o[len(o)-1].NodeName != node {
			continue
		}
		for _, e := range eo.Spec.Blocks {
			if e.Retired {
				continue
			}
			b, err := endpoint.ParseBlockEntry(eo.Spec, e)
			if err != nil {
				return fmt.Errorf("%s block %s: %w", eo.Name, e.Name, err)
			}
			// nft takes no quoted name here; ParseBlockEntry keeps it plain.
			counters = append(counters, fmt.Sprintf("add counter inet %s %s\n", nftcount.Table, nftcount.MediaCounter(e.Name)))
			lines = append(lines, count(e.Name, b))
		}
	}
	if len(counters) == 0 {
		return fmt.Errorf("no blocks of node %s in the input", node)
	}
	// Counters come before the rules that name them. Prerouting at raw - 1
	// runs before conntrack, the routing decision and every chain at a
	// standard priority, so a packet any of them drops is counted (design L755).
	_, err := fmt.Fprintf(w, "add table inet %[1]s\n"+
		"add chain inet %[1]s prerouting { type filter hook prerouting priority raw - 1; policy accept; }\n"+
		"%[2]sflush chain inet %[1]s prerouting\n%[3]s", nftcount.Table, strings.Join(counters, ""), strings.Join(lines, ""))
	return err
}

// count is the rule that counts the media packets of block name to its
// localIP and, when it differs, its advertisedIP.
func count(name string, b endpoint.Block) string {
	daddr := b.LocalIP.String()
	if b.AdvertisedIP != b.LocalIP {
		daddr = "{ " + daddr + ", " + b.AdvertisedIP.String() + " }"
	}
	return fmt.Sprintf("add rule inet %s prerouting ip daddr %s udp dport %d-%d counter name %q\n",
		nftcount.Table, daddr, b.MediaFirst, b.MediaLast, nftcount.MediaCounter(name))
}
