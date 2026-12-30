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
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// A run during which the host's bridge netfilter changed proves nothing.
func TestJudgeFormalBridgeNetfilter(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	r := readRun(t, dir)
	bn := &r.Lab.BridgeNetfilter
	bn.Changed, bn.After.OK, bn.After.Global.BridgeNfCallIptables = true, false, 1
	r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{"execution/bridge-netfilter-change: not judged yet"}}
	writeRun(t, dir, r)
	r, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil)
	const want = "execution/bridge-netfilter-change: the lab host's bridge netfilter changed during the run"
	if err != nil || r.Verdict.Value != "INVALID" || len(r.Verdict.Reasons) != 1 || r.Verdict.Reasons[0] != want {
		t.Errorf("verdict %+v, %v; want INVALID with %q", r.Verdict, err, want)
	}
}

// On the G2 path the taps' health is that of the topology with Kamailio's
// pick.
func TestEvidenceG2Taps(t *testing.T) {
	s, d, rc := evidenceRun(t)
	d.G2 = true
	chosen := d.Topology
	chosen.G2 = true
	chosen.Sets = map[string]int{"ua-a": chosen.Relays[1].SetID, "ua-b": chosen.Relays[1].SetID}
	b, err := json.Marshal(chosen)
	if err != nil {
		t.Fatal(err)
	}
	writeG2Kamailio(t, rc.Dir)
	writeFile(t, filepath.Join(rc.Dir, topologyFile), string(b))
	writeTaps(t, rc.Dir, s.Start.Add(5*time.Second), nil)
	r, err := Evidence(s, d, rc, evidenceCall)
	expect := map[runjson.ID]string{}
	for _, h := range r.CaptureHealth {
		expect[h.Capture] = string(h.Expect)
	}
	if err != nil || expect["tap-lm-worker-a"] != "idle" || expect["tap-lm-worker-b"] != "carrier" {
		t.Errorf("taps expect %q, %v; want worker-a idle and worker-b carrier", expect, err)
	}
}
