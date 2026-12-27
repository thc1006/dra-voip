//go:build g0a && linux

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

package kamailiocfg_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// kamcmd reads the settings of ReadableCfg, no other setting of g2.cfg,
// and CfgReads knows how it refuses the others.
func TestCfgGet(t *testing.T) {
	k := startG2(t, "")
	var answers strings.Builder
	get := func(group, name string) {
		// kamcmd exits with an error for a setting it cannot read.
		b, _ := k.rt.ExecOutput(t.Context(), k.name, "sh", "-c", "kamcmd cfg.get "+group+" "+name+" 2>&1 | tr '\\n' ' '")
		answers.WriteString(group + "." + name + "\t" + string(b) + "\n")
	}
	for _, m := range g0a.CfgSettingNames(string(kamailio.G2)) {
		group, name, _ := strings.Cut(m, ".")
		get(group, name)
	}
	reads, err := g0a.CfgReads(string(kamailio.G2), answers.String(), "end")
	if err != nil {
		t.Fatalf("%v; answers:\n%s", err, answers.String())
	}
	var rpc []string
	for _, r := range reads {
		if r.Source == "rpc" {
			rpc = append(rpc, r.Group+"."+r.Name)
		}
	}
	slices.Sort(rpc)
	if !slices.Equal(rpc, g0a.ReadableCfg) {
		t.Errorf("cfg.get read %q, want %q; answers:\n%s", rpc, g0a.ReadableCfg, answers.String())
	}
	t.Logf("answers:\n%s", answers.String())
}
