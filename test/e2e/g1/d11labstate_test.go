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

package g1

import (
	"io/fs"
	"maps"
	"strings"
	"testing"
)

// labFiles are a step's files as d11.sh saves them on a lab host with
// br_netfilter loaded and every setting at 0.
func labFiles() map[string]string {
	link := func(name string) string {
		return `[{"ifname":"` + name + `","linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":0,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`
	}
	return map[string]string{
		"at.txt":                "2026-12-10T14:39:01.123456789Z\n",
		"host-state-sha256.txt": strings.Repeat("e", 64) + "\n",
		"lab-commit.txt":        strings.Repeat("2", 64) + "\n",
		"lsmod.txt":             "Module Size Used by\nbr_netfilter 32768 0\nbridge 421888 1 br_netfilter\n",
		"bridge-nf-call.txt":    "bridge-nf-call-iptables 0\nbridge-nf-call-ip6tables 0\nbridge-nf-call-arptables 0\n",
		"link-lab-media.json":   link("lab-media"),
		"link-lab-mgmt.json":    link("lab-mgmt"),
		"bridge-ruleset.json":   `{"nftables":[{"metainfo":{"json_schema_version":1}},{"table":{"family":"bridge","name":"dravoip_lab","handle":75}}]}`,
	}
}

func readLab(t *testing.T, files map[string]string) (LabState, error) {
	t.Helper()
	return ReadLabState(func(name string) ([]byte, error) {
		if s, ok := files[name]; ok {
			return []byte(s), nil
		}
		return nil, fs.ErrNotExist
	})
}

func TestD11Lab(t *testing.T) {
	before, err := readLab(t, labFiles())
	if err != nil {
		t.Fatal(err)
	}
	if !before.Bridge.BrNetfilterLoaded || before.Bridge.Global == nil || string(before.Commit) != strings.Repeat("2", 64) || before.At.Nanosecond() != 123456789 {
		t.Errorf("before: %+v", before)
	}
	l := D11Lab(before, before)
	if l.NFTRuleset != "nft-ruleset" || string(l.HostStateSHA256) != strings.Repeat("e", 64) || l.NetemCalibration != "" || l.TCQdisc != "" {
		t.Errorf("lab: %+v", l)
	}
	bn := l.BridgeNetfilter
	if !bn.Before.OK || bn.After == nil || !bn.After.OK || bn.Changed || bn.Before.File != "bridge-netfilter-before" || bn.After.File != "bridge-netfilter-after" {
		t.Errorf("bridge netfilter: %+v, after %+v", bn, bn.After)
	}

	files := labFiles()
	files["bridge-nf-call.txt"] = "bridge-nf-call-iptables 1\nbridge-nf-call-ip6tables 0\nbridge-nf-call-arptables 0\n"
	after, err := readLab(t, files)
	if err != nil {
		t.Fatal(err)
	}
	if bn := D11Lab(before, after).BridgeNetfilter; !bn.Before.OK || bn.After.OK || !bn.Changed {
		t.Errorf("iptables on after the run: %+v, after %+v", bn, bn.After)
	}

	// Without br_netfilter, d11.sh finds no settings to save.
	files = labFiles()
	files["lsmod.txt"], files["bridge-nf-call.txt"] = "Module Size Used by\nbridge 421888 0\n", ""
	unloaded, err := readLab(t, files)
	if err != nil {
		t.Fatal(err)
	}
	if bn := D11Lab(unloaded, unloaded).BridgeNetfilter; !bn.Before.OK || bn.Before.Global != nil || bn.Before.BrNetfilterLoaded {
		t.Errorf("without br_netfilter: %+v", bn.Before)
	}
}

func TestReadLabStateFails(t *testing.T) {
	for name := range labFiles() {
		files := maps.Clone(labFiles())
		delete(files, name)
		if _, err := readLab(t, files); err == nil {
			t.Errorf("without %s: no error", name)
		}
	}
	files := labFiles()
	files["link-lab-mgmt.json"] = `[{"ifname":"lab-mgmt","linkinfo":{"info_kind":"veth"}}]`
	if _, err := readLab(t, files); err == nil {
		t.Error("a veth for lab-mgmt: no error")
	}
}
