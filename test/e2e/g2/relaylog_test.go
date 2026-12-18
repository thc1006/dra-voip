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

package g2

import (
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// TestRelayLog judges the relay logs of the lab check run whose call
// relay-1 carried.
func TestRelayLog(t *testing.T) {
	const offer = "[1797482077.152058] INFO: [PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi]: [control] Received command 'offer' from 127.0.0.1:35548\n"
	cut := func(relay, line string) func(*run) {
		return func(r *run) {
			r.relayLogs[relay] = strings.Join(slices.DeleteFunc(strings.SplitAfter(r.relayLogs[relay], "\n"), func(l string) bool {
				return strings.Contains(l, line)
			}), "")
		}
	}
	const callID = "PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi"
	for _, tc := range []struct {
		name      string
		change    func(*run)
		result    runjson.JudgmentResult
		reason    string
		evidence  []runjson.ID
		noCapture bool
	}{
		{"holds", func(*run) {}, "holds", "", []runjson.ID{"bridge-pcap", "g2-relay-2-log", "g2-relay-1-log"}, false},
		{"the other relay names the call", func(r *run) { r.relayLogs["relay-2"] += offer },
			"fail", "content/path-relay-log: the log of relay-2 names call PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi", nil, false},
		{"no call created", cut("relay-1", "Creating new call"),
			"fail", "content/path-relay-log: the log of relay-1 has no new call PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi", nil, false},
		{"a peer not confirmed", cut("relay-1", "as 10.77.0.21:4000"),
			"fail", "content/path-relay-log: the log of relay-1 confirms no peer 10.77.0.21:4000 of call PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi", nil, false},
		{"a peer of another call", func(r *run) {
			r.relayLogs["relay-1"] = strings.Replace(r.relayLogs["relay-1"], "[PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi/nxPkcPxVuoGbTkgRjSFC8FjE2wZ6oK9V/1 port  2009]", "[c2/t2/1 port  2009]", 1)
		}, "fail", "content/path-relay-log: the log of relay-1 confirms no peer 10.77.0.22:4001", nil, false},
		{"no log", func(r *run) { delete(r.relayLogs, "relay-2") },
			"void", "observation-requirement/path-relay-log: no log of relay-2", []runjson.ID{"bridge-pcap", "g2-relay-1-log"}, false},
		{"an empty log", func(r *run) { r.relayLogs["relay-2"] = "" },
			"void", "observation-requirement/path-relay-log: no log of relay-2", nil, false},
		{"a failure and no log", func(r *run) { cut("relay-1", "Creating new call")(r); delete(r.relayLogs, "relay-2") },
			"fail", "content/path-relay-log: the log of relay-1 has no new call", nil, false},
		{"the chosen relay has no log", func(r *run) { delete(r.relayLogs, "relay-1") },
			"void", "observation-requirement/path-relay-log: no log of relay-1", []runjson.ID{"bridge-pcap", "g2-relay-2-log"}, false},
		{"the chosen relay's log is empty", func(r *run) { r.relayLogs["relay-1"] = "" },
			"void", "observation-requirement/path-relay-log: no log of relay-1", nil, false},
		{"the chosen relay has no log and relay-2 names the call", func(r *run) { delete(r.relayLogs, "relay-1"); r.relayLogs["relay-2"] += offer },
			"fail", "content/path-relay-log: the log of relay-2 names call " + callID, nil, false},
		{"a longer Call-ID", func(r *run) {
			r.relayLogs["relay-1"] = strings.ReplaceAll(r.relayLogs["relay-1"], "["+callID, "["+callID+"2")
		},
			"fail", "content/path-relay-log: the log of relay-1 has no new call " + callID, nil, false},
		{"another relay with a longer Call-ID", func(r *run) { r.relayLogs["relay-2"] += strings.Replace(offer, callID, callID+"2", 1) },
			"holds", "", nil, false},
		{"another port", func(r *run) {
			r.relayLogs["relay-1"] = strings.Replace(r.relayLogs["relay-1"], "as 10.77.0.21:4000\n", "as 10.77.0.21:40000\n", 1)
		}, "fail", "content/path-relay-log: the log of relay-1 confirms no peer 10.77.0.21:4000 of call " + callID, nil, false},
		{"no capture and two relays name the call", func(r *run) {
			r.relayLogs["relay-2"] += strings.Replace(offer, callID, "c1", 1)
			r.relayLogs["relay-1"] += strings.Replace(offer, callID, "c1", 1)
		}, "fail", "content/path-relay-log: the log of relay-1 names call c1?the log of relay-2 names call c1", nil, true},
		{"no capture and no INVITE", func(r *run) {
			r.caller = ""
			r.relayLogs["relay-2"] += strings.Replace(offer, callID, "", 1)
			r.relayLogs["relay-1"] += strings.Replace(offer, callID, "", 1)
		}, "void", "observation-requirement/path-relay-log: open ./capture/bridge.pcap: ", nil, true},
		{"no capture and one relay names the call", func(r *run) { r.relayLogs["relay-1"] += strings.Replace(offer, callID, "c1", 1) },
			"void", "observation-requirement/path-relay-log: open ./capture/bridge.pcap: ", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, tp := lab5a(t)
			tc.change(&r)
			j := judged(t, r, tp, !tc.noCapture, "path-relay-log")
			if j.Result != tc.result || len(j.Reasons) != min(len(tc.reason), 1) || tc.reason != "" && !strings.HasPrefix(string(j.Reasons[0]), tc.reason) {
				t.Errorf("result %s, reasons %q; want %s and %q", j.Result, j.Reasons, tc.result, tc.reason)
			}
			if tc.evidence != nil && !slices.Equal(j.Evidence, tc.evidence) {
				t.Errorf("evidence %v, want %v", j.Evidence, tc.evidence)
			}
		})
	}
}
