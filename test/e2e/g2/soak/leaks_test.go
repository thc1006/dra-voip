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

package soak

import (
	"strings"
	"testing"
)

func leakFiles(_ *testing.T, f files) {
	f["end/claims.json"], f["end/pods.json"] = `{"items":[]}`, `{"items":[]}`
	f["end/endpointownerships.json"] = record(b1, b2)
	f["end/processes-w1.txt"], f["end/files-w1.txt"] = "", ""
	f["end/sockets-w1.txt"] = "udp UNCONN 0 0 0.0.0.0:53 0.0.0.0:*\n"
}

// b2Freed is the kind and the data of the only event of block b2.
const b2Freed = `"block-state","data":{"Block":"b2","From":"Cooling","To":"Available","Claim":"","Epoch":""}`

func TestLeaks(t *testing.T) {
	for _, tc := range []runCase{
		{name: "a claim left", change: func(f files) { f["end/claims.json"] = `{"items":[{"metadata":{"name":"c","namespace":"voip-ns1"}}]}` },
			kind: "soak-leaks", result: "fail", want: "claim voip-ns1/c is left"},
		{name: "a process left", change: func(f files) { f["end/processes-w1.txt"] = "7 rtpengine rtpengine -f\n" },
			kind: "soak-leaks", result: "fail", want: `"7 rtpengine rtpengine -f" left`},
		{name: "a socket left", change: func(f files) { f["end/sockets-w1.txt"] = "udp UNCONN 0 0 192.0.2.3:2063 0.0.0.0:*\n" },
			kind: "soak-leaks", result: "fail", want: "a socket left on block b1"},
		{name: "a gate's socket left", change: func(f files) { f["end/sockets-w1.txt"] = "udp UNCONN 0 0 192.0.2.3:3001 0.0.0.0:*\n" },
			kind: "soak-leaks", result: "fail", want: "a socket left on block b1"},
		{name: "a list of claims missing", change: remove("end/claims.json"), kind: "soak-leaks", result: "void", want: "claims.json"},
		{name: "no record left", change: func(f files) { f["end/endpointownerships.json"] = `{"items":[]}` },
			kind: "soak-leaks", result: "void", want: "0 nodes with an EndpointOwnership at the end"},
		{name: "no socket read", change: func(f files) { f["end/sockets-w1.txt"] = "" }, kind: "soak-leaks", result: "void", want: "no socket of w1"},
		{name: "a block still Cooling", change: replace("node-logs/w1.last.log", `"Block":"b2","From":"Cooling","To":"Available"`, `"Block":"b2","From":"Cleaning","To":"Cooling"`),
			kind: "soak-leaks", result: "fail", want: "block b2 of w1 is Cooling after the last relay ended"},
		{name: "a block quarantined without a BlockQuarantine", change: replace("node-logs/w1.last.log", `"Block":"b2","From":"Cooling","To":"Available"`, `"Block":"b2","From":"Cooling","To":"Quarantined"`),
			kind: "soak-leaks", result: "fail", want: "block b2 of w1 is Quarantined after the last relay ended"},
		{name: "a block never used", change: replace("node-logs/w1.last.log", b2Freed, `"publish-resources","data":{"devices":{"b2":""}}`)},
		{name: "a Cooling block published as free", change: func(f files) {
			log, freed := f["node-logs/w1.last.log"], strings.Replace(b2Freed, "b2", "b1", 1)
			i := strings.LastIndex(log, freed)
			f["node-logs/w1.last.log"] = log[:i] + `"publish-resources","data":{"devices":{"b1":""}}` + log[i+len(freed):]
		}, kind: "soak-leaks", result: "fail", want: "block b1 of w1 is Cooling after the last relay ended"},
		{name: "a block never seen free", change: replace("node-logs/w1.last.log", b2Freed, `"publish-resources","data":{"devices":{"b2":"x:NoSchedule"}}`),
			kind: "soak-leaks", result: "void", want: "no state of block b2"},
	} {
		t.Run(tc.name, tc.run)
	}
}
