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
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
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
	got, err := chosenTopology(dir, g2Topology(), m01)
	if err != nil || got.Sets["ua-a"] != 390960 || got.Sets["ua-b"] != 399761 {
		t.Fatalf("chosenTopology() sets %v, %v; want ua-a in relay-1's set 390960", got.Sets, err)
	}
	kept, ok, err := runTopology(dir)
	if !ok || err != nil || kept.Sets["ua-a"] != 390960 {
		t.Errorf("topology.json: sets %v, %v, %v; want the pick", kept.Sets, ok, err)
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
	got, _, rerr := runTopology(rc.Dir)
	if err != nil || rerr != nil || got.Sets["ua-a"] != 390960 || got.Sets["ua-c"] != 390960 {
		t.Errorf("chooseRelay() keeps sets %v, %v, %v; want ua-a and ua-c in relay-1's set 390960", got.Sets, err, rerr)
	}
}

// offered is ua's INVITE of call id and its offer, which relay r of gt
// takes.
func offered(t *testing.T, gt topology.Topology, ua, id string, r topology.Relay) []capture.UDP {
	t.Helper()
	caller, err := gt.UA(ua)
	if err != nil {
		t.Fatal(err)
	}
	kam := netip.AddrPortFrom(gt.Kamailio.IP, gt.SIPPort)
	src, gate := netip.AddrPortFrom(caller.IP, gt.SIPPort), netip.AddrPortFrom(r.IP, r.NGPort)
	invite := fmt.Sprintf("INVITE sip:x@%s SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK%s\r\nFrom: <sip:%s@x>;tag=f\r\nTo: <sip:x@x>\r\nCall-ID: %s\r\nCSeq: 1 INVITE\r\nContent-Length: 0\r\n\r\n",
		kam, src, id, ua, id)
	return []capture.UDP{{Src: src, Dst: kam, Payload: []byte(invite)},
		{Src: kam, Dst: gate, Payload: fmt.Appendf(nil, "%s d7:call-id%d:%s7:command5:offere", id, len(id), id)},
		{Src: gate, Dst: kam, Payload: []byte(id + " d6:result2:oke")}}
}

// response is Kamailio's response with status, under To tag tag, to ua's
// INVITE of call id.
func response(t *testing.T, gt topology.Topology, ua, id, status, tag string) capture.UDP {
	t.Helper()
	caller, err := gt.UA(ua)
	if err != nil {
		t.Fatal(err)
	}
	return capture.UDP{Src: netip.AddrPortFrom(gt.Kamailio.IP, gt.SIPPort), Dst: netip.AddrPortFrom(caller.IP, gt.SIPPort),
		Payload: fmt.Appendf(nil, "SIP/2.0 %s\r\nFrom: <sip:%s@x>;tag=f\r\nTo: <sip:x@x>;tag=%s\r\nCall-ID: %s\r\nCSeq: 1 INVITE\r\nContent-Length: 0\r\n\r\n", status, ua, tag, id)}
}

// In M20 stop-relay ua-c's call has its own relay, which may be any,
// whatever set the run gave ua-c.
func TestChooseRelayPerCall(t *testing.T) {
	gt := g2Topology()
	gt.Sets["ua-c"] = 390960
	item := &Item{Item: baseline.Item{CaseID: "M20", Variant: "stop-relay"}}
	for _, a := range gt.Relays {
		for _, c := range gt.Relays {
			rc := RunContext{Dir: t.TempDir(), Item: item}
			if err := os.MkdirAll(filepath.Join(rc.Dir, "capture"), 0o755); err != nil {
				t.Fatal(err)
			}
			pcaptest.WriteUDP(t, filepath.Join(rc.Dir, "capture/bridge.pcap"), slices.Concat(offered(t, gt, "ua-a", "ua-a", a), offered(t, gt, "ua-c", "ua-c", c)))
			err := labOps{Deps{Topology: gt, G2: true}}.chooseRelay(rc, m01)
			got, ok, rerr := runTopology(rc.Dir)
			if err != nil || rerr != nil || !ok || got.Sets["ua-a"] != a.SetID || got.Sets["ua-c"] != c.SetID {
				t.Errorf("ua-a by %s, ua-c by %s: %v, %v; sets %v", a.Name, c.Name, err, rerr, got.Sets)
			}
		}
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
