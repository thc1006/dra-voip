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
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestOfferedKeys replays the SIP and NG datagrams of a lab check run's
// call, which Kamailio sent to relay-1's gate under its RelayEpoch.
func TestOfferedKeys(t *testing.T) {
	pcap, err := os.ReadFile("../../media/g0b/testdata/g2-sip-ng.pcap")
	if err != nil {
		t.Fatal(err)
	}
	relay2 := topology.Relay{Host: topology.Host{Name: "relay-2", IP: netip.MustParseAddr("10.77.0.12")}, SetID: 399761, NGPort: 16439}
	relay1 := topology.Relay{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.0.11")}, SetID: 390960, NGPort: 16450}
	for _, tc := range []struct {
		name   string
		change func(*run, *topology.Topology) bool // false leaves no capture
		result runjson.JudgmentResult
		reason string
	}{
		{"holds", func(*run, *topology.Topology) bool { return true }, "holds", ""},
		{"another epoch", func(r *run, _ *topology.Topology) bool { r.re.Spec.Epoch = "e2"; return true },
			"fail", `content/path-offered-keys: the offer to relay-1 has dra-relay-epoch "bd84b48c13d892e0dfbd4010cffde4df", not "e2"`},
		{"another claim", func(r *run, _ *topology.Topology) bool { r.re.Spec.ClaimUID = "u2"; return true },
			"fail", `content/path-offered-keys: the offer to relay-1 has dra-claim-uid "2b56ae6c-a273-4b82-a384-a0d5e5449128", not "u2"`},
		{"another set", func(r *run, _ *topology.Topology) bool { r.re.Spec.SetID = 399761; return true },
			"fail", "content/path-offered-keys: the offer went to relay-1 of set 390960, not to set 399761 of RelayEpoch re-1"},
		{"no offer taken", func(_ *run, tp *topology.Topology) bool { tp.Relays = tp.Relays[:1]; return true },
			"void", "observation-requirement/path-offered-keys: no relay of dravoip-g0b took an offer of call"},
		{"no capture", func(*run, *topology.Topology) bool { return false },
			"void", "observation-requirement/path-offered-keys: open ./capture/bridge.pcap: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, tp := passing(), topology.G0b()
			r.re.Spec.ClaimUID, r.re.Spec.Epoch, r.re.Spec.SetID = "2b56ae6c-a273-4b82-a384-a0d5e5449128", "bd84b48c13d892e0dfbd4010cffde4df", 390960
			tp.Relays = []topology.Relay{relay2, relay1}
			captured := tc.change(&r, &tp)
			dir := r.write(t)
			call := filepath.Join(dir, "call")
			b, err := json.Marshal(tp)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(call, "topology.json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
			if captured {
				if err := os.MkdirAll(filepath.Join(call, "capture"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(call, "capture", "bridge.pcap"), pcap, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			js, _, err := Judgments(dir, call, time.Time{}, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-offered-keys" })
			if i < 0 {
				t.Fatal("no judgment path-offered-keys")
			}
			j := js[i]
			if want := []runjson.ID{"bridge-pcap", "g2-relayepoch"}; j.Kind != "path" || !slices.Equal(j.Evidence, want) {
				t.Errorf("kind %s, evidence %v; want path and %v", j.Kind, j.Evidence, want)
			}
			if j.Result != tc.result || len(j.Reasons) != min(len(tc.reason), 1) || tc.reason != "" && !strings.HasPrefix(string(j.Reasons[0]), tc.reason) {
				t.Errorf("result %s, reasons %q; want %s and %q", j.Result, j.Reasons, tc.result, tc.reason)
			}
		})
	}
}
