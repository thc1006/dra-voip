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

package lab

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ProbeCounter returns the packet count of the dravoip:probe rule in the
// output of nft -j list table bridge dravoip_lab, after checking that chain
// pre and chain post are filter chains on their hooks and that the rule is
// in pre. A caller sends a probe frame between two reads.
func ProbeCounter(nftJSON []byte) (uint64, error) {
	var doc struct {
		Nftables []struct {
			Chain *struct {
				Family string `json:"family"`
				Table  string `json:"table"`
				Name   string `json:"name"`
				Type   string `json:"type"`
				Hook   string `json:"hook"`
			} `json:"chain"`
			Rule *struct {
				Family  string                       `json:"family"`
				Table   string                       `json:"table"`
				Chain   string                       `json:"chain"`
				Comment string                       `json:"comment"`
				Expr    []map[string]json.RawMessage `json:"expr"`
			} `json:"rule"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(nftJSON, &doc); err != nil {
		return 0, fmt.Errorf("nft JSON: %w", err)
	}
	hooks := map[string]string{}
	rules := 0
	var packets *uint64
	for _, o := range doc.Nftables {
		if c := o.Chain; c != nil && c.Family == "bridge" && c.Table == "dravoip_lab" {
			hooks[c.Name] = c.Type + " " + c.Hook
		}
		r := o.Rule
		if r == nil || r.Family != "bridge" || r.Table != "dravoip_lab" || r.Comment != "dravoip:probe" {
			continue
		}
		if r.Chain != "pre" {
			return 0, fmt.Errorf("dravoip:probe rule is in chain %q, want pre", r.Chain)
		}
		rules++
		for _, e := range r.Expr {
			if raw, ok := e["counter"]; ok {
				var c struct {
					Packets *uint64 `json:"packets"`
				}
				if err := json.Unmarshal(raw, &c); err != nil {
					return 0, fmt.Errorf("dravoip:probe counter: %w", err)
				}
				packets = c.Packets
			}
		}
	}
	switch {
	case hooks["pre"] != "filter prerouting" || hooks["post"] != "filter postrouting":
		return 0, fmt.Errorf("want filter chains pre on prerouting and post on postrouting, have %v", hooks)
	case rules != 1:
		return 0, fmt.Errorf("%d rules commented dravoip:probe, want 1", rules)
	case packets == nil:
		return 0, errors.New("dravoip:probe rule has no counter")
	}
	return *packets, nil
}
