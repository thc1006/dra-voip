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
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const kamcmd = "exec dravoip-g0a-kamailio kamcmd -s " + ctlSocket + " cfg.get "

func TestCfgReads(t *testing.T) {
	// Both settings have a fixup, which cfg.get refuses: their values come
	// from the config the container ran, and no kamcmd is run for them.
	f := m01Host(t)
	s, err := runSession(t.Context(), m01Deps(t, f), topology.G0a(), runDir(t), "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	var want []runjson.CfgRead
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		want = append(want, runjson.CfgRead{At: at, Group: "core", Name: "use_dns_failover", Value: "0", Source: "config"},
			runjson.CfgRead{At: at, Group: "tm", Name: "cancel_b_method", Value: "1", Source: "config"})
	}
	if len(s.Setup.CfgReads) != len(want) || len(s.Problems) > 0 {
		t.Fatalf("reads %+v, problems %q; want %+v", s.Setup.CfgReads, s.Problems, want)
	}
	for i, r := range s.Setup.CfgReads {
		if r.Reason != configReason(G0Cfg, sha256Hex(kamailio.G0)) {
			t.Errorf("read %d has reason %q", i, r.Reason)
		}
		r.Reason = ""
		if r != want[i] {
			t.Errorf("read %d is %+v, want %+v", i, r, want[i])
		}
	}
	if slices.ContainsFunc(f.calls(), func(c string) bool { return strings.HasPrefix(c, kamcmd) }) {
		t.Error("kamcmd ran for a variable cfg.get refuses")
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
	es.Setup.CfgReads = s.Setup.CfgReads
	r := evidence(t, ev, es)
	if k := r.Kamailio; k == nil || k.Image != runjson.ImageID(es.Setup.Containers[2].Image) || k.CfgSHA256 != sums["kamailio-cfg"] ||
		k.SetsSHA256 != sums["kamailio-sets"] || !slices.Equal(k.CfgReads, s.Setup.CfgReads) ||
		!maps.Equal(k.Modparams, map[string]string{"rtpengine.ping_interval": "60", "rtpengine.ping_mode": "1",
			"rtpengine.rtpengine_tout_ms": "1000", "rtpengine.rtpengine_retr": "5"}) {
		t.Errorf("kamailio %+v", r.Kamailio)
	}
}

// readable stands kamailioCfg in for a test with a variable cfg.get reads.
func readable(t *testing.T) {
	old := kamailioCfg
	kamailioCfg = []kamailioVar{{group: "core", name: "debug"}}
	t.Cleanup(func() { kamailioCfg = old })
}

func TestCfgReadsRPC(t *testing.T) {
	readable(t)
	f := m01Host(t).on(kamcmd+"core debug", fixed("2\n", nil))
	s, err := runSession(t.Context(), m01Deps(t, f), topology.G0a(), runDir(t), "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	want := []runjson.CfgRead{{At: "start", Group: "core", Name: "debug", Value: "2", Source: "rpc"},
		{At: "end", Group: "core", Name: "debug", Value: "2", Source: "rpc"}}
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
			if strings.HasPrefix(c, p) && (len(got) == 0 || got[len(got)-1] != p) {
				got = append(got, p)
			}
		}
	}
	if want := []string{"logs dravoip-g0a-kamailio", kamcmd, run("ua-b "), "call ended", kamcmd,
		"exec dravoip-g0a-ua-a sh -c printf"}; !slices.Equal(got, want) {
		t.Errorf("calls in order %q, want %q", got, want)
	}
}

func TestCfgReadsFail(t *testing.T) {
	readable(t)
	f := m01Host(t).on(kamcmd+"core debug", fixed("", exit(1)))
	s, err := runSession(t.Context(), m01Deps(t, f), topology.G0a(), runDir(t), "r1", m01)
	if err != nil {
		t.Fatalf("runSession = %v, want the run to go on", err)
	}
	if len(s.Problems) != 2 || !strings.Contains(s.Problems[0], "kamcmd") || len(s.Setup.CfgReads) != 0 {
		t.Errorf("problems %q, reads %+v", s.Problems, s.Setup.CfgReads)
	}
}

func sha256Hex(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func TestConfigValue(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "kamailio"), 0o755); err != nil {
		t.Fatal(err)
	}
	dns, cancel := kamailioVar{group: "core", name: "use_dns_failover", def: "0"}, kamailioVar{group: "tm", name: "cancel_b_method", def: "1"}
	for _, tc := range []struct{ cfg, sets, dns, cancel, err string }{
		{cfg: string(kamailio.G0), sets: "listen=udp:10.77.10.5:5060\n", dns: "0", cancel: "1"},
		{cfg: "use_dns_failover=1\nmodparam(\"tm\", \"cancel_b_method\", 2)\n", dns: "1", cancel: "2"},
		{cfg: "# use_dns_failover=1\n#modparam(\"tm\", \"cancel_b_method\", 2)\n", dns: "0", cancel: "1"},
		// The last one counts.
		{cfg: "use_dns_failover=1\nuse_dns_failover=0\n", dns: "0", cancel: "1"},
		// Set in a form or a place it does not read: an error, not the default.
		{cfg: "use_dns_failover = yes\n", err: "use_dns_failover"},
		{cfg: "modparam(\"tm\", \"cancel_b_method\", \"2\")\n", err: "cancel_b_method"},
		{cfg: "#!ifdef WITH_X\nuse_dns_failover=1\n#!endif\n", err: "#!ifdef"},
		{cfg: "#!ifndef A\n#!ifdef B\n#!endif\n#!else\nuse_dns_failover=1\n#!endif\n", err: "#!ifndef A"},
		{cfg: "#!define X 1\n", err: "#!define"},
		{cfg: "!!ifdef WITH_X\nuse_dns_failover=1\n!!endif\n", err: "#!ifdef"},
		{cfg: "!!define X 1\n", err: "#!define"},
		// A condition around other lines leaves the values as read.
		{cfg: "#!ifdef WITH_X\nmodparam(\"rtpengine\", \"write_sdp_pv\", \"$avp(sdp)\")\n#!endif\nuse_dns_failover=1\n", dns: "1", cancel: "1"},
		{sets: "use_dns_failover=1\n", err: "g0-sets.cfg"},
	} {
		writeFile(t, dir, "kamailio/g0.cfg", tc.cfg)
		writeFile(t, dir, "kamailio/g0-sets.cfg", tc.sets)
		d, err1 := configValue(dir, G0Cfg, dns)
		c, err2 := configValue(dir, G0Cfg, cancel)
		err := errors.Join(err1, err2)
		switch {
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("config %q, sets %q: %v; want an error naming %s", tc.cfg, tc.sets, err, tc.err)
		case tc.err == "" && (d != tc.dns || c != tc.cancel || err != nil):
			t.Errorf("config %q: %s, %s (%v); want %s, %s", tc.cfg, d, c, err, tc.dns, tc.cancel)
		}
	}
}

func TestCfgReadsEvidence(t *testing.T) {
	// The values come from the config only with the evidence that the
	// container ran it: the file the run wrote, and kamailio -c's ok.
	for _, tc := range []struct {
		name   string
		change func(dir string)
		want   string
	}{
		{"config changed", func(dir string) { writeFile(t, dir, "kamailio/g0.cfg", string(kamailio.G0)+"\n") }, "not the config the run wrote"},
		{"no kamailio -c log", func(dir string) { _ = os.Remove(filepath.Join(dir, KamailioCheckLog)) }, KamailioCheckLog},
		{"kamailio -c not ok", func(dir string) { writeFile(t, dir, KamailioCheckLog, "error\n") }, "config file ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := runDir(t)
			f := m01Host(t).on("logs dravoip-g0a-kamailio", func([]string) (string, string, error) {
				tc.change(dir)
				return "G0-READY\n", "", nil
			})
			s, err := runSession(t.Context(), m01Deps(t, f), topology.G0a(), dir, "r1", m01)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Setup.CfgReads) > 0 || len(s.Problems) == 0 || !strings.Contains(s.Problems[0], tc.want) {
				t.Errorf("reads %+v, problems %q; want none and a problem naming %q", s.Setup.CfgReads, s.Problems, tc.want)
			}
		})
	}
}

func TestKamailioRecordEvidence(t *testing.T) {
	reads := func() Session {
		s := testSession()
		for _, at := range []runjson.CfgReadAt{"start", "end"} {
			for _, k := range kamailioCfg {
				s.Setup.CfgReads = append(s.Setup.CfgReads, runjson.CfgRead{At: at, Group: k.group, Name: k.name, Value: k.def,
					Source: "config", Reason: configReason(G0Cfg, sha256Hex(kamailio.G0))})
			}
		}
		return s
	}
	dir := evidenceRunDir(t)
	if r := evidence(t, dir, reads()); r.Kamailio == nil {
		t.Fatal("no kamailio record with the evidence of the config")
	}
	writeFile(t, dir, "kamailio/g0.cfg", string(kamailio.G0)+"# changed\n")
	if r := evidence(t, dir, reads()); r.Kamailio != nil {
		t.Error("kamailio record for a config that is not the one the values came from")
	}
	writeFile(t, dir, "kamailio/g0.cfg", string(kamailio.G0))
	if err := os.Remove(filepath.Join(dir, KamailioCheckLog)); err != nil {
		t.Fatal(err)
	}
	if r := evidence(t, dir, reads()); r.Kamailio != nil {
		t.Error("kamailio record without kamailio -c's log")
	}
}

func TestKamailioConfigReads(t *testing.T) {
	dir := evidenceRunDir(t)
	reads, err := KamailioConfigReads(dir, G0Cfg, "end")
	if err != nil || len(reads) != len(kamailioCfg) || reads[0].At != "end" || reads[0].Source != "config" || reads[0].Reason == "" {
		t.Fatalf("reads %+v, %v", reads, err)
	}
	if err := os.Remove(filepath.Join(dir, KamailioCheckLog)); err != nil {
		t.Fatal(err)
	}
	if _, err := KamailioConfigReads(dir, G0Cfg, "end"); err == nil || !strings.Contains(err.Error(), KamailioCheckLog) {
		t.Errorf("without kamailio -c's log: %v", err)
	}
}

// A G2 run's reads come from the chart's g2.cfg alone, as its Pod has it.
func TestKamailioConfigReadsG2(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"kamailio", "logs"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, dir, KamailioCheckLog, "config file ok, exiting...\n")
	writeFile(t, dir, G2Cfg, strings.TrimSuffix(string(kamailio.G2), "\n"))
	reads, err := KamailioConfigReads(dir, G2Cfg, "start")
	if err != nil {
		t.Fatal(err)
	}
	reason := configReason(G2Cfg, sha256Hex([]byte(strings.TrimSuffix(string(kamailio.G2), "\n"))))
	for i, want := range []string{"0", "1"} {
		if r := reads[i]; r.Value != want || r.Reason != reason {
			t.Errorf("read %d is %+v, want value %s and reason %q", i, r, want, reason)
		}
	}
	writeFile(t, dir, G2Cfg, string(kamailio.G2)+"# changed\n")
	if _, err := KamailioConfigReads(dir, G2Cfg, "start"); err == nil || !strings.Contains(err.Error(), "not the config") {
		t.Errorf("changed g2.cfg: %v, want an error", err)
	}
	// A stage of another commit has another g2.cfg.
	reads, err = StageConfigReads(dir, G2Cfg, "end")
	if err != nil || len(reads) != 2 || reads[0].At != "end" || reads[0].Value != "0" || !strings.Contains(reads[0].Reason, sha256Hex([]byte(string(kamailio.G2)+"# changed\n"))) {
		t.Errorf("StageConfigReads() = %+v, %v; want both reads of the changed g2.cfg", reads, err)
	}
	writeFile(t, dir, KamailioCheckLog, "ERROR: bad config file\n")
	if _, err := StageConfigReads(dir, G2Cfg, "end"); err == nil || !strings.Contains(err.Error(), "config file ok") {
		t.Errorf("a refused g2.cfg: %v, want an error", err)
	}
}

func TestModparams(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "g0.cfg")
	for _, tc := range []struct{ cfg, interval, mode, tout string }{
		{string(kamailio.G0), "60", "1", "1000"},
		{string(kamailio.G0) + "modparam(\"rtpengine\", \"ping_interval\", 0)\n", "0", "1", "1000"},
		{string(kamailio.G0) + "# modparam(\"rtpengine\", \"ping_mode\", 0)\nmodparam(\"rtpengine\",\"ping_mode\",2)\n", "60", "2", "1000"},
		{string(kamailio.G0) + "modparam(\"rtpengine\", \"rtpengine_tout_ms\", 500)\n", "60", "1", "500"},
	} {
		writeFile(t, dir, "g0.cfg", tc.cfg)
		m, err := Modparams(cfg)
		if err != nil || m["rtpengine.ping_interval"] != tc.interval || m["rtpengine.ping_mode"] != tc.mode ||
			m["rtpengine.rtpengine_tout_ms"] != tc.tout || m["rtpengine.rtpengine_retr"] != "5" {
			t.Errorf("modparams = %v, %v; want %s, %s, %s and 5", m, err, tc.interval, tc.mode, tc.tout)
		}
	}
	for _, p := range []string{`modparam("rtpengine", "rtpengine_tout_ms", 1000)`, `modparam("rtpengine", "rtpengine_retr", 5)`} {
		if !strings.Contains(string(kamailio.G0), p) {
			t.Errorf("g0.cfg does not set %s", p)
		}
	}
	if !strings.Contains(string(kamailio.G0), `loadmodule "cfg_rpc.so"`) || !strings.Contains(string(kamailio.G0), `modparam("ctl", "binrpc", "`+ctlSocket+`")`) {
		t.Error("g0.cfg does not have the ctl module listen on ctlSocket for cfg.get")
	}
}
