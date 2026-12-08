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
	)
	old := procModules
	t.Cleanup(func() { procModules = old })
	for _, tc := range []struct {
		name, modules string
		rules         []string
		want          runjson.Reason
	}{
		{"numgen loaded", tables + numgen, []string{block, half}, ""},
		{"numgen missing", tables, []string{block, half}, "precondition/kernel-module: nft_numgen not loaded"},
		{"numgen not needed", tables, []string{block}, ""},
		{"nothing loaded", "", []string{half}, "precondition/kernel-module: nf_tables and nft_numgen not loaded"},
		{"nft_numgen_x is not nft_numgen", tables + "nft_numgen_x 1 0 - Live 0x0\n", []string{half}, "precondition/kernel-module: nft_numgen not loaded"},
	} {
		procModules = filepath.Join(t.TempDir(), "modules")
		if err := os.WriteFile(procModules, []byte(tc.modules), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := CheckModules(tc.rules...); err != nil || got != tc.want {
			t.Errorf("%s: CheckModules = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	procModules = filepath.Join(t.TempDir(), "none")
	if _, err := CheckModules(half); err == nil {
		t.Error("no modules file: no error")
	}
}
