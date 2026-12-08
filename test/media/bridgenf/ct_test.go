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
	"strings"
	"testing"
)

// ruleset is nft -j list ruleset with one rule per family given.
func ruleset(rules ...string) string {
	return `{"nftables": [{"metainfo": {"version": "1.1.3", "json_schema_version": 1}}` +
		strings.Join(append([]string{""}, rules...), ",\n") + "]}"
}

const (
	bridgeCtState = `{"rule": {"family": "bridge", "table": "filter", "chain": "forward", "handle": 4, "expr": [` +
		`{"match": {"op": "in", "left": {"ct": {"key": "state"}}, "right": "established"}}, {"accept": null}]}}`
	inetCtState = `{"rule": {"family": "inet", "table": "host_firewall", "chain": "input", "handle": 9, "expr": [` +
		`{"match": {"op": "in", "left": {"ct": {"key": "state"}}, "right": "established"}}, {"accept": null}]}}`
	bridgeHelper = `{"rule": {"family": "bridge", "table": "filter", "chain": "forward", "handle": 5, "expr": [{"ct helper": "sip-5060"}]}}`
	bridgeMark   = `{"rule": {"family": "bridge", "table": "filter", "chain": "forward", "handle": 6, "expr": [` +
		`{"mangle": {"key": {"ct": {"key": "mark"}}, "value": 1}}]}}`
	bridgePlain = `{"rule": {"family": "bridge", "table": "dravoip_lab", "chain": "pre", "handle": 3, "comment": "dravoip:probe", "expr": [` +
		`{"match": {"op": "==", "left": {"meta": {"key": "iifname"}}, "right": "lm-probe"}}, {"counter": {"packets": 0, "bytes": 0}}]}}`
)

func TestBridgeCtRules(t *testing.T) {
	for name, tc := range map[string]struct {
		doc  string
		want bool
	}{
		"bridge ct state":  {ruleset(bridgePlain, bridgeCtState), true},
		"bridge ct helper": {ruleset(bridgeHelper), true},
		"bridge ct mark":   {ruleset(bridgeMark), true},
		"inet ct only":     {ruleset(bridgePlain, inetCtState), false},
		"no rules":         {ruleset(), false},
		// As nft 1.1.3 lists a ct helper declared in a bridge table.
		"bridge ct helper object": {ruleset(`{"table": {"family": "bridge", "name": "other", "handle": 6}}`,
			`{"ct helper": {"family": "bridge", "name": "sip5060", "table": "other", "handle": 2, "type": "sip", "protocol": "udp", "l3proto": "ip"}}`), true},
		"bridge ct timeout object":     {ruleset(`{"ct timeout": {"family": "bridge", "name": "t", "table": "other", "handle": 3, "protocol": "udp", "l3proto": "ip", "policy": {"unreplied": 30}}}`), true},
		"bridge ct expectation object": {ruleset(`{"ct expectation": {"family": "bridge", "name": "e", "table": "other", "handle": 4, "protocol": "tcp", "dport": 5060, "timeout": 60000, "size": 12}}`), true},
		"inet ct helper object":        {ruleset(`{"ct helper": {"family": "inet", "name": "sip5060", "table": "f", "handle": 2, "type": "sip", "protocol": "udp", "l3proto": "ip"}}`), false},
		// A ct count on a set or map element sets up conntrack when the set
		// is declared.
		"bridge set stmt ct count": {ruleset(`{"set": {"family": "bridge", "name": "m", "table": "t", "type": "ipv4_addr", "handle": 2, "flags": ["dynamic"], "stmt": [{"ct count": {"val": 5, "inv": true}}]}}`), true},
		"bridge set elem ct count": {ruleset(`{"set": {"family": "bridge", "name": "m", "table": "t", "type": "ipv4_addr", "handle": 2, "flags": ["dynamic"], "elem": [{"elem": {"val": "192.0.2.1", "ct count": {"val": 5, "inv": true}}}]}}`), true},
		"bridge map stmt ct count": {ruleset(`{"map": {"family": "bridge", "name": "m", "table": "t", "type": "ipv4_addr", "map": "verdict", "handle": 2, "stmt": [{"ct count": {"val": 5}}]}}`), true},
		"inet set stmt ct count":   {ruleset(`{"set": {"family": "inet", "name": "m", "table": "t", "type": "ipv4_addr", "handle": 2, "stmt": [{"ct count": {"val": 5}}]}}`), false},
		// A synproxy object takes the conntrack hooks without any ct key.
		"bridge synproxy object":   {ruleset(`{"synproxy": {"family": "bridge", "name": "sp", "table": "t", "handle": 2, "mss": 1460, "wscale": 7, "flags": ["timestamp", "sack-perm"]}}`), true},
		"inet synproxy object":     {ruleset(`{"synproxy": {"family": "inet", "name": "sp", "table": "t", "handle": 2, "mss": 1460, "wscale": 7}}`), false},
		"bridge xt conntrack":      {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "conntrack"}}]}}`), true},
		"bridge xt state":          {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "state"}}]}}`), true},
		"bridge xt connbytes":      {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "connbytes"}}]}}`), true},
		"bridge xt helper":         {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "helper"}}]}}`), true},
		"bridge xt connlabel":      {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "connlabel"}}]}}`), true},
		"bridge xt connmark":       {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "connmark"}}]}}`), true},
		"bridge xt among":          {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "among"}}]}}`), false},
		"bridge xt target mark":    {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "target", "name": "connmark"}}]}}`), false},
		"bridge xt target SNAT":    {ruleset(`{"rule": {"family": "bridge", "table": "nat", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "target", "name": "SNAT"}}]}}`), true},
		"bridge xt target DNAT":    {ruleset(`{"rule": {"family": "bridge", "table": "nat", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "target", "name": "DNAT"}}]}}`), true},
		"bridge xt target dnat":    {ruleset(`{"rule": {"family": "bridge", "table": "nat", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "target", "name": "dnat"}}]}}`), false},
		"inet xt conntrack":        {ruleset(`{"rule": {"family": "inet", "table": "t", "chain": "c", "handle": 3, "expr": [{"xt": {"type": "match", "name": "conntrack"}}]}}`), false},
		"bridge rule adding to @m": {ruleset(`{"rule": {"family": "bridge", "table": "t", "chain": "c", "handle": 4, "expr": [{"set": {"op": "add", "elem": {"payload": {"protocol": "ip", "field": "saddr"}}, "set": "@m"}}]}}`), false},
	} {
		if got, err := BridgeCtRules([]byte(tc.doc)); err != nil || got != tc.want {
			t.Errorf("%s: BridgeCtRules = %v, %v; want %v", name, got, err, tc.want)
		}
	}
	for name, doc := range map[string]string{
		"not JSON":       "table bridge filter {",
		"no nftables":    "{}",
		"null nftables":  `{"nftables": null}`,
		"top-level list": "[]",
		"set not object": `{"nftables": [{"set": 5}]}`,
	} {
		if got, err := BridgeCtRules([]byte(doc)); err == nil {
			t.Errorf("%s: BridgeCtRules = %v, nil; want an error", name, got)
		}
	}
}

func TestCtRules(t *testing.T) {
	for _, tc := range []struct {
		doc  string
		want bool
	}{
		{ruleset(inetCtState), true},
		{ruleset(bridgeCtState), true},
		{ruleset(bridgePlain), false},
	} {
		if got, err := CtRules([]byte(tc.doc)); err != nil || got != tc.want {
			t.Errorf("CtRules(%s) = %v, %v; want %v", tc.doc, got, err, tc.want)
		}
	}
	if _, err := CtRules([]byte("{}")); err == nil {
		t.Error("CtRules({}) did not fail")
	}
}
