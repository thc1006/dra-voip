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
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestCfgReadsAnswers(t *testing.T) {
	const cfg = `debug=2
disable_tcp = yes
modparam("tm", "fr_inv_timer", 120000)
#!ifdef WITH_FORK
modparam("htable", "htable", "delb=>size=8;")
#!else
#!ifndef WITH_B
modparam("htable", "htable", "both=>size=1;")
#!endif
modparam("htable", "htable", "none=>size=2;")
#!endif
modparam("htable", "htable", "fork=>size=4;")
request_route {
	$var(x) = 1;
}
`
	const none, fixup = "error: 400 - Failed to get the variable", "error: 400 - Variable exists, but it is not readable via RPC interface"
	const answers = "core.debug\t2 \ncore.disable_tcp\t" + none + " \ntm.fr_inv_timer\t" + fixup + " \nhtable.htable\t" + none + " \n"
	want := []runjson.CfgRead{
		{At: "end", Group: "core", Name: "debug", Value: "2", Source: "rpc"},
		{At: "end", Group: "core", Name: "disable_tcp", Value: "yes", Source: "config", Reason: "cfg.get: " + none},
		{At: "end", Group: "tm", Name: "fr_inv_timer", Value: "120000", Source: "config", Reason: "cfg.get: " + fixup},
		{At: "end", Group: "htable", Name: "htable", Value: "delb=>size=8;", Source: "config", Reason: "cfg.get: " + none + "; g2.cfg sets it under #!ifdef WITH_FORK"},
		{At: "end", Group: "htable", Name: "htable", Value: "both=>size=1;", Source: "config", Reason: "cfg.get: " + none + "; g2.cfg sets it under the #!else of #!ifdef WITH_FORK and #!ifndef WITH_B"},
		{At: "end", Group: "htable", Name: "htable", Value: "none=>size=2;", Source: "config", Reason: "cfg.get: " + none + "; g2.cfg sets it under the #!else of #!ifdef WITH_FORK"},
		{At: "end", Group: "htable", Name: "htable", Value: "fork=>size=4;", Source: "config", Reason: "cfg.get: " + none},
	}
	got, err := CfgReads(cfg, answers, "end")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("CfgReads() = %+v, %v; want %+v", got, err, want)
	}
	for _, tc := range []struct{ old, new, want string }{
		{"core.debug\t2 ", "core.debug\t" + none, `cfg.get core.debug at the end answered "` + none + `"`},
		{"core.debug\t2 ", "core.debug\terror: connection refused", `cfg.get core.debug at the end answered "error: connection refused"`},
		{"core.disable_tcp\t" + none, "x", `cfg.get core.disable_tcp at the end answered ""`},
		{"htable.htable\t" + none, "htable.htable\t", `cfg.get htable.htable at the end answered ""`},
	} {
		if _, err := CfgReads(cfg, strings.Replace(answers, tc.old, tc.new, 1), "end"); err == nil || err.Error() != tc.want {
			t.Errorf("CfgReads() with %q for %q = %v, want %q", tc.new, tc.old, err, tc.want)
		}
	}
}
