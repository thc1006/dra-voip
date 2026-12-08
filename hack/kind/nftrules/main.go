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
// on a kind node: for each block of the EndpointOwnerships in the YAML on
// stdin that is not retired, the counter media-<device name> and the rule
// that counts the packets to its media ports. Rerunning it keeps the
// counters' values.
//
// Usage: nftrules <manifests.yaml
package main

import (
	"encoding/json"
	"errors"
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
	if err := rules(os.Stdout, os.Stdin); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "nftrules: %v\n", err)
		os.Exit(1)
	}
}

// rules writes the batch for the EndpointOwnerships in r. An add of a
// counter that exists does nothing, and only our chain is flushed.
func rules(w io.Writer, r io.Reader) error {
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
		if eo.Kind != "EndpointOwnership" {
			continue
		}
		for _, e := range eo.Spec.Blocks {
			if e.Retired {
				continue
			}
			b, err := parse(eo.Spec, e)
			if err != nil {
				return fmt.Errorf("%s block %s: %w", eo.Name, e.Name, err)
			}
			// nft takes no quoted name here; CheckName keeps it plain.
			counters = append(counters, fmt.Sprintf("add counter inet %s %s\n", nftcount.Table, nftcount.MediaCounter(e.Name)))
			lines = append(lines, count(e.Name, b))
		}
	}
	if len(counters) == 0 {
		return errors.New("no blocks in the input")
	}
	// Counters come before the rules that name them.
	_, err := fmt.Fprintf(w, "add table inet %[1]s\n"+
		"add chain inet %[1]s input { type filter hook input priority 0; policy accept; }\n"+
		"%[2]sflush chain inet %[1]s input\n%[3]s", nftcount.Table, strings.Join(counters, ""), strings.Join(lines, ""))
	return err
}

// parse checks e as dra-voip-node does before its values go into nft's
// input.
func parse(spec v1alpha1.EndpointOwnershipSpec, e v1alpha1.BlockEntry) (endpoint.Block, error) {
	raw := func(l v1alpha1.ListenerSpec) endpoint.RawListener {
		return endpoint.RawListener{Transport: l.Transport, BindIP: l.BindIP, Port: int64(l.Port)}
	}
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: spec.Realm, LocalIP: spec.LocalIP, AdvertisedIP: e.AdvertisedIP,
		MediaFirst: e.MediaFirst, MediaLast: e.MediaLast, GateIngress: raw(e.GateIngress), RelayBackend: raw(e.RelayBackend),
		KamailioSetID: int64(e.KamailioSetID), Authority: e.Authority})
	if err != nil {
		return endpoint.Block{}, err
	}
	return b, endpoint.CheckName(e.Name, b)
}

// count is the rule that counts the media packets of block name to its
// localIP and, when it differs, its advertisedIP.
func count(name string, b endpoint.Block) string {
	daddr := b.LocalIP.String()
	if b.AdvertisedIP != b.LocalIP {
		daddr = "{ " + daddr + ", " + b.AdvertisedIP.String() + " }"
	}
	return fmt.Sprintf("add rule inet %s input ip daddr %s udp dport %d-%d counter name %q\n",
		nftcount.Table, daddr, b.MediaFirst, b.MediaLast, nftcount.MediaCounter(name))
}
