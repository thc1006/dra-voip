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
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestCheckModules(t *testing.T) {
	const (
		half   = "add rule inet dravoip in ip saddr 10.77.10.21 numgen inc mod 2 == 0 counter drop"
		block  = "add rule inet dravoip in ip saddr 10.77.10.21 counter drop"
		tables = "nf_tables 372736 772 nft_ct, Live 0xffffffffc1023000\n"
		numgen = "nft_numgen 12288 3 - Live 0xffffffffc18c4000\n"
		snat   = "ip saddr 10.77.11.0/24 ip daddr != 10.77.11.0/24 meta l4proto udp snat to 10.77.10.21"
		nat    = "nf_conntrack 1 0 - Live 0x0\nnf_nat 1 0 - Live 0x0\nnft_chain_nat 1 0 - Live 0x0\nnft_nat 1 0 - Live 0x0\n"
	)
	dir := t.TempDir()
	oldModules, oldBuiltin, oldRelease := procModules, libModules, osRelease
	t.Cleanup(func() { procModules, libModules, osRelease = oldModules, oldBuiltin, oldRelease })
	procModules, libModules, osRelease = filepath.Join(dir, "modules"), dir, filepath.Join(dir, "osrelease")
	writeFile(t, dir, "osrelease", "6.12.88+deb13-amd64\n")
	builtin := filepath.Join(dir, "6.12.88+deb13-amd64", "modules.builtin")
	if err := os.Mkdir(filepath.Dir(builtin), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, modules, builtin string
		rules                  []string
		want                   runjson.Reason
	}{
		{"numgen loaded", tables + numgen, "", []string{block, half}, ""},
		{"numgen missing", tables, "", []string{block, half}, "precondition/kernel-module: nft_numgen not loaded"},
		{"numgen not needed", tables, "", []string{block}, ""},
		{"nothing loaded", "", "", []string{half}, "precondition/kernel-module: nf_tables and nft_numgen not loaded"},
		{"nft_numgen_x is not nft_numgen", tables + "nft_numgen_x 1 0 - Live 0x0\n", "", []string{half}, "precondition/kernel-module: nft_numgen not loaded"},
		{"both built in", "", "kernel/net/netfilter/nf_tables.ko\nkernel/net/netfilter/nft_numgen.ko\n", []string{half}, ""},
		{"nf_tables built in", numgen, "kernel/net/netfilter/nf_tables.ko\n", []string{half}, ""},
		{"nat missing", tables, "", []string{snat}, "precondition/kernel-module: nf_conntrack and nf_nat and nft_chain_nat and nft_nat not loaded"},
		{"nat loaded", tables + nat, "", []string{snat}, ""},
	} {
		writeFile(t, dir, "modules", tc.modules)
		writeFile(t, filepath.Dir(builtin), "modules.builtin", tc.builtin)
		if got, err := CheckModules(tc.rules...); err != nil || got != tc.want {
			t.Errorf("%s: CheckModules = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	writeFile(t, dir, "modules", tables)
	if err := os.Remove(builtin); err != nil {
		t.Fatal(err)
	}
	if got, err := CheckModules(block); err != nil || got != "" {
		t.Errorf("no modules.builtin: CheckModules = %q, %v; want \"\"", got, err)
	}
	// A list may be passed more than once.
	need := []string{"nf_tables"}
	for range 2 {
		if got, err := MissingModules(need...); err != nil || got != "" {
			t.Errorf("MissingModules(%q) = %q, %v; want \"\"", need, got, err)
		}
	}
	procModules = filepath.Join(dir, "none")
	if _, err := CheckModules(half); err == nil {
		t.Error("no modules file: no error")
	}
}
