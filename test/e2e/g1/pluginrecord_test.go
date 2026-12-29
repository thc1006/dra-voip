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
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReadPlugin(t *testing.T) {
	line := func(second, message, rest string) string {
		return "2026-12-30T06:00:" + second + `.000000+00:00 worker-a kubelet[232]: I1230 06:00:00.000000     232 dra_plugin_manager.go:147] "` + message + `" ` + rest + "\n"
	}
	conn := func(second, driver, connected string) string {
		return line(second, "Connection changed", `logger="DRA registration handler" driverName="`+driver+`" endpoint="/var/lib/kubelet/plugins/dra.voip/dra.sock" connected=`+connected)
	}
	unregistered := func(second, left string) string {
		return line(second, "Unregistered DRA plugin", `logger="DRA registration handler" driverName="dra.voip" endpoint="/var/lib/kubelet/plugins/dra.voip/dra.sock" numPlugins=`+left)
	}
	up := line("00", "Deleted ResourceSlices", `logger="DRA registration handler.startup" fieldSelector="spec.nodeName=worker-a"`) + conn("01", "dra.voip", "true")
	deleted := line("35", "Deleted ResourceSlices", `logger="DRA registration handler.driver-cleanup" driverName="dra.voip" fieldSelector="spec.driver=dra.voip,spec.nodeName=worker-a"`)
	lost, back := conn("10", "dra.voip", "false"), conn("14", "dra.voip", "true")
	for _, tc := range []struct{ name, journal, want string }{
		{"kept", up, "01"},
		{"lost, then unregistered", up + lost + unregistered("12", "0") + back, "14 10-14"},
		{"unregistered while connected", up + unregistered("10", "0") + conn("12", "dra.voip", "false") + back, "14 10-14"},
		{"twice", up + lost + back + conn("20", "dra.voip", "false") + conn("21", "dra.voip", "true"), "21 10-14 20-21"},
		{"killed, unregistered late", up + conn("05", "dra.voip", "false") + deleted + unregistered("50", "0") + conn("51", "dra.voip", "true"), "51 5-51 deleted 35"},
		{"not back", up + lost + line("40", "SyncLoop", ""), "40 10-40 open"},
		{"another plugin of the driver left", up + unregistered("10", "1") + back, "14"},
		{"another driver lost", up + conn("10", "example.com", "false") + back, "14"},
		{"another driver unregistered", up + strings.ReplaceAll(unregistered("10", "0"), "dra.voip", "example.com"), "10"},
		{"another driver connected", up + lost + conn("11", "example.com", "true") + back, "14 10-14"},
		{"cut", up + lost + back + strings.TrimSuffix(line("20", "SyncLoop", ""), "\n"), "20 10-14 void"},
		{"lines dropped", up + "2026-12-30T06:00:09.000000+00:00 worker-a systemd-journald[99]: Suppressed 12 messages from kubelet.service\n" + back, "14 void"},
		{"kubelet restarted", up + strings.ReplaceAll(back, "[232]", "[501]"), "14 void"},
	} {
		r := ReadPlugin(tc.journal)
		got := []string{r.Last.Format("05")}
		for _, g := range r.Gaps {
			got = append(got, fmt.Sprintf("%d-%d", g.From.Second(), g.To.Second()))
			if !g.Back {
				got = append(got, "open")
			}
		}
		for _, at := range r.Deleted {
			got = append(got, "deleted "+at.Format("05"))
		}
		got = append(got, slices.Repeat([]string{"void"}, len(r.Voids))...)
		if s := strings.Join(got, " "); s != tc.want || r.First.Second() != 0 {
			t.Errorf("%s: ReadPlugin() = %q from %s, want %q from second 0: %+v", tc.name, s, r.First, tc.want, r)
		}
	}
}
