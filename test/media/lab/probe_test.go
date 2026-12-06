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
	"strings"
	"testing"
)

// nft -j list table bridge dravoip_lab, one object per line.
const probeJSON = `{"nftables": [
{"metainfo": {"version": "1.1.3", "json_schema_version": 1}},
{"table": {"family": "bridge", "name": "dravoip_lab", "handle": 7}},
{"chain": {"family": "bridge", "table": "dravoip_lab", "name": "pre", "handle": 1, "type": "filter", "hook": "prerouting", "prio": 0, "policy": "accept"}},
{"chain": {"family": "bridge", "table": "dravoip_lab", "name": "post", "handle": 2, "type": "filter", "hook": "postrouting", "prio": 0, "policy": "accept"}},
{"rule": {"family": "bridge", "table": "dravoip_lab", "chain": "pre", "handle": 3, "comment": "dravoip:probe", "expr": [{"match": {"op": "==", "left": {"meta": {"key": "iifname"}}, "right": "lm-probe"}}, {"match": {"op": "==", "left": {"payload": {"protocol": "ether", "field": "type"}}, "right": 34997}}, {"counter": {"packets": 3, "bytes": 180}}]}},
{"rule": {"family": "bridge", "table": "dravoip_lab", "chain": "pre", "handle": 4, "comment": "dravoip:spoof-lm-ua-1", "expr": [{"match": {"op": "==", "left": {"meta": {"key": "iifname"}}, "right": "lm-ua-1"}}, {"counter": {"packets": 9, "bytes": 540}}, {"drop": null}]}}
]}`

// withoutLine drops the line of probeJSON that contains s.
func withoutLine(s string) string {
	var keep []string
	for l := range strings.SplitSeq(probeJSON, "\n") {
		if !strings.Contains(l, s) {
			keep = append(keep, l)
		}
	}
	return strings.Replace(strings.Join(keep, "\n"), "}},\n]}", "}}\n]}", 1)
}

func TestProbeCounter(t *testing.T) {
	if n, err := ProbeCounter([]byte(probeJSON)); err != nil || n != 3 {
		t.Errorf("ProbeCounter = %d, %v; want 3", n, err)
	}
	for name, doc := range map[string]string{
		"no post":         withoutLine(`"name": "post"`),
		"no pre":          withoutLine(`"name": "pre"`),
		"pre not hooked":  strings.Replace(probeJSON, `"hook": "prerouting"`, `"hook": "input"`, 1),
		"no probe rule":   withoutLine(`dravoip:probe`),
		"no counter":      strings.Replace(probeJSON, `{"counter": {"packets": 3, "bytes": 180}}`, `{"accept": null}`, 1),
		"two probe rules": strings.Replace(probeJSON, "dravoip:spoof-lm-ua-1", "dravoip:probe", 1),
		"other table":     strings.ReplaceAll(probeJSON, `"dravoip_lab"`, `"other"`),
		"pre elsewhere":   strings.Replace(probeJSON, `"dravoip_lab", "name": "pre"`, `"other", "name": "pre"`, 1),
		"pre in inet":     strings.Replace(probeJSON, `"bridge", "table": "dravoip_lab", "name": "pre"`, `"inet", "table": "dravoip_lab", "name": "pre"`, 1),
		"probe elsewhere": strings.Replace(probeJSON, `"dravoip_lab", "chain": "pre", "handle": 3`, `"other", "chain": "pre", "handle": 3`, 1),
		"probe in post":   strings.Replace(probeJSON, `"chain": "pre", "handle": 3`, `"chain": "post", "handle": 3`, 1),
		"pre of type nat": strings.Replace(probeJSON, `"name": "pre", "handle": 1, "type": "filter"`, `"name": "pre", "handle": 1, "type": "nat"`, 1),
		"named counter":   strings.Replace(probeJSON, `{"counter": {"packets": 3, "bytes": 180}}`, `{"counter": "probe"}`, 1),
		"not JSON":        "table bridge dravoip_lab {",
	} {
		if n, err := ProbeCounter([]byte(doc)); err == nil {
			t.Errorf("%s: ProbeCounter = %d, nil; want an error", name, n)
		}
	}
}
