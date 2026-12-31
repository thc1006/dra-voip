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
	t.Parallel()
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
			r, tp := lab5a(t)
			captured := tc.change(&r, &tp)
			j := judged(t, r, tp, captured, "path-offered-keys")
			if want := []runjson.ID{"bridge-pcap", "g2-relayepoch"}; !slices.Equal(j.Evidence, want) {
				t.Errorf("evidence %v, want %v", j.Evidence, want)
			}
			if j.Result != tc.result || len(j.Reasons) != min(len(tc.reason), 1) || tc.reason != "" && !strings.HasPrefix(string(j.Reasons[0]), tc.reason) {
				t.Errorf("result %s, reasons %q; want %s and %q", j.Result, j.Reasons, tc.result, tc.reason)
			}
		})
	}
}

// lab5a is passing with the RelayEpoch, topology and relay logs of the lab
// check run whose call the bridge capture fixture holds.
func lab5a(t *testing.T) (run, topology.Topology) {
	t.Helper()
	r, tp := passing(), topology.G0b()
	r.re.Spec.ClaimUID, r.re.Spec.Epoch, r.re.Spec.SetID = "2b56ae6c-a273-4b82-a384-a0d5e5449128", "bd84b48c13d892e0dfbd4010cffde4df", 390960
	tp.Relays = []topology.Relay{
		{Host: topology.Host{Name: "relay-2", IP: netip.MustParseAddr("10.77.0.12")}, SetID: 399761, NGPort: 16439},
		{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.0.11")}, SetID: 390960, NGPort: 16450},
	}
	r.relayLogs = map[string]string{}
	for _, name := range []string{"relay-1", "relay-2"} {
		b, err := os.ReadFile("testdata/relaylog/relay-" + name + ".log")
		if err != nil {
			t.Fatal(err)
		}
		r.relayLogs[name] = string(b)
	}
	return r, tp
}

// writeFormal lays out r with tp and, if captured, the bridge capture
// fixture as a formal run.
func writeFormal(t *testing.T, r run, tp topology.Topology, captured bool) (dir, call string) {
	t.Helper()
	dir = r.write(t)
	call = filepath.Join(dir, "call")
	b, err := json.Marshal(tp)
	if err == nil {
		err = os.WriteFile(filepath.Join(call, "topology.json"), b, 0o644)
	}
	if err == nil && captured {
		b, err = os.ReadFile("../../media/g0b/testdata/g2-sip-ng.pcap")
		if err == nil {
			err = os.MkdirAll(filepath.Join(call, "capture"), 0o755)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(call, "capture", "bridge.pcap"), b, 0o644)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return dir, call
}

// judged returns the judgment id, of kind path, of r laid out by
// writeFormal.
func judged(t *testing.T, r run, tp topology.Topology, captured bool, id string) runjson.Judgment {
	t.Helper()
	dir, call := writeFormal(t, r, tp, captured)
	js, _, err := Judgments(dir, call, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == runjson.ID(id) })
	if i < 0 || js[i].Kind != "path" {
		t.Fatalf("no judgment %s of kind path", id)
	}
	return js[i]
}
