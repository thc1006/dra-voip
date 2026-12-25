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

package g0b

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// g2SIPNG holds the SIP and NG datagrams of a lab check run's call on the
// G2 path: Kamailio sent ua-a's call to relay-1's gate, on worker-a.
const g2SIPNG = "testdata/g2-sip-ng.pcap"

// g2Topology is that run's topology before the call: ua-a in relay-2's
// set, which Kamailio did not pick.
func g2Topology() topology.Topology {
	t := topology.G0b()
	t.G2 = true
	t.Relays = []topology.Relay{
		{Host: topology.Host{Name: "relay-2", IP: netip.MustParseAddr("10.77.0.12")}, SetID: 399761, NGPort: 16439, MediaMin: 2878, MediaMax: 3245, Backend: 26439},
		{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.0.11")}, SetID: 390960, NGPort: 16450, MediaMin: 1938, MediaMax: 2361, Backend: 26450},
	}
	t.Sets = map[string]int{"ua-a": 399761, "ua-b": 399761}
	return t
}

// g2RunDir is a run directory whose bridge capture holds that call.
func g2RunDir(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(g2SIPNG)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "capture", "bridge.pcap"), string(b))
	return dir
}

// The run keeps the topology with Kamailio's pick for its analysis.
func TestChosenTopology(t *testing.T) {
	dir := g2RunDir(t)
	calls := []g0a.Call{m01}
	got, err := chosenTopology(dir, g2Topology(), calls, m01)
	if err != nil || got.Sets["ua-a"] != 390960 || got.Sets["ua-b"] != 399761 {
		t.Fatalf("chosenTopology() sets %v, %v; want ua-a in relay-1's set 390960", got.Sets, err)
	}
	kept, ok, err := runTopology(dir, calls)
	if !ok || err != nil || kept.Sets["ua-a"] != 390960 {
		t.Errorf("topology.json: sets %v, %v, %v; want the pick", kept.Sets, ok, err)
	}
	// The choice read first stands, and one that differs later is an error.
	writeFile(t, filepath.Join(dir, topologyFile), `{"Sets": {"ua-a": 399761}, "RelayUnknown": []}`)
	if got, err := chosenTopology(dir, g2Topology(), calls, m01); err == nil || got.Sets["ua-a"] != 399761 {
		t.Errorf("chosenTopology() after another choice: sets %v, %v; want an error and set 399761", got.Sets, err)
	}
	// A file that does not parse is not written again.
	writeFile(t, filepath.Join(dir, topologyFile), "{")
	if _, err := chosenTopology(dir, g2Topology(), calls, m01); err == nil {
		t.Error("chosenTopology() of a cut topology.json: no error")
	}
	if b, err := os.ReadFile(filepath.Join(dir, topologyFile)); err != nil || string(b) != "{" {
		t.Errorf("topology.json %q, %v; want it as it was", b, err)
	}
}

// Which calls of a run have no known relay is read from topology.json, not
// guessed; one that an earlier g0run wrote is certain of the first call only.
func TestRunTopologyUnknown(t *testing.T) {
	dir := t.TempDir()
	two := (&Item{Item: baseline.Item{CaseID: "M20", Variant: "stop-relay"}}).calls(m01)
	for _, tc := range []struct {
		file  string
		calls []g0a.Call
		want  []string
	}{
		{`{"Sets": {"ua-a": 1, "ua-c": 2}, "RelayUnknown": []}`, two, nil},
		{`{"Sets": {"ua-a": 1, "ua-c": 2}, "RelayUnknown": ["ua-a"]}`, two, []string{"ua-a"}},
		{`{"Sets": {"ua-a": 1, "ua-c": 2}}`, two, []string{"ua-c"}},
		{`{"Sets": {"ua-a": 1, "ua-c": 2}}`, two[:1], nil},
	} {
		writeFile(t, filepath.Join(dir, topologyFile), tc.file)
		if got, ok, err := runTopology(dir, tc.calls); !ok || err != nil || !slices.Equal(got.RelayUnknown, tc.want) {
			t.Errorf("%s of %d calls: relay unknown for %q, %v, %v; want %q", tc.file, len(tc.calls), got.RelayUnknown, ok, err, tc.want)
		}
	}
}

// A run of two calls keeps the pick for each caller. The capture has one
// call, so both callers have its caller's address here.
func TestChooseRelayOfEachCall(t *testing.T) {
	d := Deps{Topology: g2Topology(), G2: true}
	d.Topology.Sets["ua-c"] = 399761
	a, _ := d.Topology.UA("ua-a")
	for i, ua := range d.Topology.UAs {
		if ua.Name == "ua-c" {
			d.Topology.UAs[i].IP = a.IP
		}
	}
	rc := RunContext{Dir: g2RunDir(t), Item: &Item{Item: baseline.Item{CaseID: "crosstalk", Variant: "same-relay"}}}
	err := labOps{d}.chooseRelay(rc, m01)
	got, _, rerr := runTopology(rc.Dir, rc.Item.calls(m01))
	if err != nil || rerr != nil || len(got.RelayUnknown) > 0 || got.Sets["ua-a"] != 390960 || got.Sets["ua-c"] != 390960 {
		t.Errorf("chooseRelay() keeps sets %v, %v, %v; want ua-a and ua-c in relay-1's set 390960", got.Sets, err, rerr)
	}
}

func isSyntaxError(err error) bool {
	_, ok := errors.AsType[*json.SyntaxError](err)
	return ok
}

// A run whose topology.json does not parse is not judged on another.
func TestAnalyzeCutTopology(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Open("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "lab"), 0o700), lab.WriteRecord(filepath.Join(dir, "lab", "verdict.json"), lab.FinalVerdict{})); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, topologyFile), "{")
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(offline.Input) (offline.Result, error) {
		t.Error("analyzed a run whose topology.json does not parse")
		return offline.Result{}, nil
	}
	if _, err := Analyze(dir, oracle.Params{}); !isSyntaxError(err) {
		t.Errorf("Analyze() = %v, want the topology's syntax error", err)
	}
}
