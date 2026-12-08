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

package bridgenf

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// BridgeCtRules reports whether any object of the bridge family in the
// output of nft -j list ruleset uses conntrack.
func BridgeCtRules(nftJSON []byte) (bool, error) {
	return ctRules(nftJSON, "bridge")
}

// CtRules is BridgeCtRules for the objects of every family.
func CtRules(nftJSON []byte) (bool, error) {
	return ctRules(nftJSON, "")
}

// ctRules reports whether any object of family, or of every family if it
// is empty, uses conntrack: a rule with a ct expression or statement or
// an xt match or target from ctMatches or ctTargets, a ct or synproxy
// object, or a set or map whose elements carry a ct count. Each object
// takes the conntrack hooks for its family as it is set up, even when no
// rule refers to it.
func ctRules(nftJSON []byte, family string) (bool, error) {
	var doc struct {
		Nftables *[]map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(nftJSON, &doc); err != nil {
		return false, fmt.Errorf("nft JSON: %w", err)
	}
	if doc.Nftables == nil {
		return false, errors.New("nft JSON has no nftables list")
	}
	for _, o := range *doc.Nftables {
		for k, raw := range o {
			var v map[string]any
			if err := json.Unmarshal(raw, &v); err != nil {
				return false, fmt.Errorf("nft JSON %s: %w", k, err)
			}
			if (family == "" || v["family"] == family) && (strings.HasPrefix(k, "ct ") || k == "synproxy" || usesCt(v)) {
				return true, nil
			}
		}
	}
	return false, nil
}

// ctMatches and ctTargets are the xt matches and targets, as the ebtables
// compatibility layer loads them, whose setup takes the conntrack hooks.
// Others do not, such as the among match or ebtables's own lower-case dnat.
var (
	ctMatches = []string{"conntrack", "state", "connbytes", "helper", "connlabel", "connmark"}
	ctTargets = []string{"SNAT", "DNAT"}
)

// usesCt finds a "ct" key, as in a match on ct state, a "ct ..." key, as
// in a ct helper statement, or an xt match or target from ctMatches or
// ctTargets, at any depth.
func usesCt(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		if xt, ok := v["xt"].(map[string]any); ok {
			name, _ := xt["name"].(string)
			if xt["type"] == "match" && slices.Contains(ctMatches, name) || xt["type"] == "target" && slices.Contains(ctTargets, name) {
				return true
			}
		}
		for k, e := range v {
			if k == "ct" || strings.HasPrefix(k, "ct ") || usesCt(e) {
				return true
			}
		}
	case []any:
		for _, e := range v {
			if usesCt(e) {
				return true
			}
		}
	}
	return false
}
