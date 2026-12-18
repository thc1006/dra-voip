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
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// On the G2 path the query goes to the gate Kamailio chose, with the
// from-tag and dra-* keys of Kamailio's offer.
func TestQueryRelayG2(t *testing.T) {
	f := &fakeVMs{t: t, answer: func(vmCall) (string, string, error) { return "d6:result2:oke", "", nil }}
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: g2Topology(), Now: time.Now, G2: true}
	rc := RunContext{RunID: "20261217T043437Z-5a5a", Dir: g2RunDir(t)}
	if err := queryRelay(t.Context(), d, rc, "/tools", m01, "PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi"); err != nil {
		t.Fatal(err)
	}
	want := "10.78.0.11: /tools/ngquery -ng 10.77.0.11:16450 -call-id PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi -timeout 300ms" +
		" -key from-tag=MPDmLvz5eJWu9qvnTM4-dtJE-ShV4XRr -key dra-proto=2 -key dra-claim-uid=2b56ae6c-a273-4b82-a384-a0d5e5449128" +
		" -key dra-relay-epoch=bd84b48c13d892e0dfbd4010cffde4df -key dra-request-id=20261217T043437Z-5a5a-query-ua-a"
	if got := f.argvs(); len(got) != 1 || got[0] != want {
		t.Errorf("commands\n%q\nwant\n%q", got, want)
	}
	// Without the offer no gate is asked.
	writeFile(t, filepath.Join(rc.Dir, "capture", "bridge.pcap"), string(emptyPCAP))
	if err := queryRelay(t.Context(), d, rc, "/tools", m01, "PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi"); err == nil || len(f.argvs()) != 1 {
		t.Errorf("query without the offer: %v, commands %q", err, f.argvs())
	}
}

// A query the gate would refuse is not sent.
func TestQueryKeysMissing(t *testing.T) {
	offer := map[string]string{"from-tag": "f1", "dra-proto": "2", "dra-claim-uid": "u1", "dra-relay-epoch": "e1"}
	for k := range offer {
		o := maps.Clone(offer)
		delete(o, k)
		if keys, err := queryKeys(o, "q1"); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("offer without %s: %q, %v", k, keys, err)
		}
	}
}

// M20's port block on the G2 path drops what the caller sends the relay
// Kamailio chose, not the relay of its set.
func TestBlockOnPick(t *testing.T) {
	d := Deps{Lab: lab.G0b(), Topology: g2Topology(), G2: true}
	rc := RunContext{RunID: "20261217T043437Z-5a5a", Dir: g2RunDir(t)}
	tm := g0a.Timed{After: g0a.InjectAfter, ID: g0a.BlockID, Kind: "port-block", Rule: "own set"}
	got, err := labOps{d}.blockOnPick(rc, m01, tm)
	want := `add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21 ip daddr 10.77.0.11 udp dport 1938-2361 counter drop comment "dravoip:block"`
	if err != nil || got.Rule != want {
		t.Errorf("block %q, %v; want %q", got.Rule, err, want)
	}
	// Off the G2 path, and for another step, the rule stays.
	d.G2 = false
	if got, err := (labOps{d}).blockOnPick(rc, m01, tm); err != nil || got.Rule != "own set" {
		t.Errorf("G0b block %q, %v; want it as it was", got.Rule, err)
	}
	d.G2, tm.Kind = true, "stop-relay"
	if got, err := (labOps{d}).blockOnPick(rc, m01, tm); err != nil || got.Rule != "own set" {
		t.Errorf("stop-relay step %q, %v; want it as it was", got.Rule, err)
	}
}
