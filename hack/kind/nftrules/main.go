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
// stdin, the counter media-<device name> and the rule that counts the
// packets to its media ports. Rerunning it keeps the counters' values.
//
// Usage: nftrules <manifests.yaml
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/util/yaml"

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
		for _, b := range eo.Spec.Blocks {
			line, err := count(eo.Spec.LocalIP, b)
			if err != nil {
				return fmt.Errorf("%s: %w", eo.Name, err)
			}
			// nft takes no quoted name here; IsDeviceName keeps it plain.
			counters = append(counters, "add counter inet dravoip media-"+b.Name+"\n")
			lines = append(lines, line)
		}
	}
	if len(counters) == 0 {
		return errors.New("no blocks in the input")
	}
	// Counters come before the rules that name them.
	_, err := fmt.Fprintf(w, "add table inet dravoip\n"+
		"add chain inet dravoip input { type filter hook input priority 0; policy accept; }\n"+
		"%sflush chain inet dravoip input\n%s", strings.Join(counters, ""), strings.Join(lines, ""))
	return err
}

// count is the rule that counts b's media packets to localIP and, when it
// differs, b's advertisedIP. The values are checked first, as they go into
// nft's input.
func count(localIP string, b v1alpha1.BlockEntry) (string, error) {
	if !endpoint.IsDeviceName(b.Name) {
		return "", fmt.Errorf("block name %q is not a device name", b.Name)
	}
	local, err := netip.ParseAddr(localIP)
	if err != nil {
		return "", err
	}
	adv, err := netip.ParseAddr(b.AdvertisedIP)
	if err != nil {
		return "", err
	}
	if local.Is4() != adv.Is4() || b.MediaFirst < 1 || b.MediaFirst > b.MediaLast || b.MediaLast > 65535 {
		return "", fmt.Errorf("block %s: addresses %s, %s or media %d-%d out of shape", b.Name, local, adv, b.MediaFirst, b.MediaLast)
	}
	family, daddr := "ip", local.String()
	if local.Is6() {
		family = "ip6"
	}
	if adv != local {
		daddr = "{ " + local.String() + ", " + adv.String() + " }"
	}
	return fmt.Sprintf("add rule inet dravoip input %s daddr %s udp dport %d-%d counter name %q\n",
		family, daddr, b.MediaFirst, b.MediaLast, "media-"+b.Name), nil
}
