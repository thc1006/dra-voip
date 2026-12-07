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

package g0a

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const kamcmd = "exec dravoip-g0a-kamailio kamcmd -s " + ctlSocket + " cfg.get "

func TestCfgReads(t *testing.T) {
	f := m01Host(t)
	dir := runDir(t)
	s, err := runSession(t.Context(), m01Deps(t, f), dir, "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	want := []runjson.CfgRead{{At: "start", Group: "core", Name: "use_dns_failover", Value: "0"}, {At: "start", Group: "tm", Name: "cancel_b_method", Value: "1"},
		{At: "end", Group: "core", Name: "use_dns_failover", Value: "0"}, {At: "end", Group: "tm", Name: "cancel_b_method", Value: "1"}}
	if !slices.Equal(s.Setup.CfgReads, want) || len(s.Problems) > 0 {
		t.Errorf("reads %+v, problems %q; want %+v", s.Setup.CfgReads, s.Problems, want)
	}
	// Once Kamailio is ready and before a UA starts; after the call and
	// before a UA is told to quit.
	var got []string
	for _, c := range f.calls() {
		if slices.Contains(got, "exec dravoip-g0a-ua-a sh -c printf") {
			break
		}
		for _, p := range []string{"logs dravoip-g0a-kamailio", kamcmd, run("ua-b "), "call ended", "exec dravoip-g0a-ua-a sh -c printf"} {
			if strings.HasPrefix(c, p) && (len(got) == 0 || got[len(got)-1] != p || p == kamcmd) {
				got = append(got, p)
			}
		}
	}
	if want := []string{"logs dravoip-g0a-kamailio", kamcmd, kamcmd, run("ua-b "), "call ended", kamcmd, kamcmd,
		"exec dravoip-g0a-ua-a sh -c printf"}; !slices.Equal(got, want) {
		t.Errorf("calls in order %q, want %q", got, want)
	}

	ev := evidenceRunDir(t)
	files, err := evidenceFiles(ev, m01)
	if err != nil {
		t.Fatal(err)
	}
	sums := map[runjson.ID]runjson.SHA256{}
	for _, f := range files {
		sums[f.ID] = f.SHA256
	}
	es := testSession()
	es.Setup.CfgReads = want
	r := evidence(t, ev, es)
	if k := r.Kamailio; k == nil || k.Image != runjson.ImageID(es.Setup.Containers[2].Image) || k.CfgSHA256 != sums["kamailio-cfg"] ||
		k.SetsSHA256 != sums["kamailio-sets"] || !slices.Equal(k.CfgReads, want) ||
		!maps.Equal(k.Modparams, map[string]string{"rtpengine.ping_interval": "60", "rtpengine.ping_mode": "1"}) {
		t.Errorf("kamailio %+v", r.Kamailio)
	}
}

func TestCfgReadsFail(t *testing.T) {
	f := m01Host(t).on(kamcmd+"tm", fixed("", exit(1)))
	s, err := runSession(t.Context(), m01Deps(t, f), runDir(t), "r1", m01)
	if err != nil {
		t.Fatalf("runSession = %v, want the run to go on", err)
	}
	if len(s.Problems) != 2 || !strings.Contains(s.Problems[0], "kamcmd") || len(s.Setup.CfgReads) != 2 {
		t.Errorf("problems %q, reads %+v", s.Problems, s.Setup.CfgReads)
	}
	// Without all four reads, there is no valid record.
	ev := evidenceRunDir(t)
	es := testSession()
	es.Setup.CfgReads = s.Setup.CfgReads
	if r := evidence(t, ev, es); r.Kamailio != nil {
		t.Errorf("kamailio %+v with two reads", r.Kamailio)
	}
}

func TestModparams(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "g0.cfg")
	for _, tc := range []struct{ cfg, interval, mode string }{
		{string(kamailio.G0), "60", "1"},
		{string(kamailio.G0) + "modparam(\"rtpengine\", \"ping_interval\", 0)\n", "0", "1"},
		{string(kamailio.G0) + "# modparam(\"rtpengine\", \"ping_mode\", 0)\nmodparam(\"rtpengine\",\"ping_mode\",2)\n", "60", "2"},
	} {
		writeFile(t, dir, "g0.cfg", tc.cfg)
		m, err := modparams(cfg)
		if err != nil || m["rtpengine.ping_interval"] != tc.interval || m["rtpengine.ping_mode"] != tc.mode {
			t.Errorf("modparams = %v, %v; want %s and %s", m, err, tc.interval, tc.mode)
		}
	}
	if !strings.Contains(string(kamailio.G0), `loadmodule "cfg_rpc.so"`) || !strings.Contains(string(kamailio.G0), `modparam("ctl", "binrpc", "`+ctlSocket+`")`) {
		t.Error("g0.cfg does not have the ctl module listen on ctlSocket for cfg.get")
	}
}
