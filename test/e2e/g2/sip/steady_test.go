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

package sip

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

func TestSteady(t *testing.T) {
	t.Parallel()
	r, c := ng13Run(t)
	t0, _, _ := established(r.onBridge(c.ID))
	end := t0.Add(ng13Length)
	for _, tc := range []struct {
		name       string
		edit       func(r *Run)
		late       time.Duration // of the end
		fail, void string        // a reason of each, "" for none
	}{
		{name: "holds"},
		{name: "hung up between two whole seconds", late: -300 * time.Millisecond},
		{name: "hung up 5 s before the end", late: 5 * time.Second, fail: "ua-a: the BYE at", void: "but the capture ends there"},
		{name: "100 packets lost to ua-b", edit: func(r *Run) { r.B.In = slices.Delete(slices.Clone(r.B.In), 500, 600) }, fail: "ua-a/relay-1/ua-b: "},
		{name: "ua-b exits with 1", edit: func(r *Run) { r.B.Exit = "1" }, void: `ua-b's sipua exited with "1"`},
		{name: "no capture", edit: func(r *Run) { r.Bridge, r.Unread = nil, map[string]string{"capture/bridge.pcap": "missing or empty"} },
			void: "capture/bridge.pcap: missing or empty"},
		{name: "no 200", edit: func(r *Run) {
			for _, ls := range []*[]SIPLine{&r.A.SIP, &r.B.SIP} {
				*ls = slices.DeleteFunc(slices.Clone(*ls), func(l SIPLine) bool { return l.Status == 200 && l.CSeq == 1 })
			}
			r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), "SIP/2.0 200") })
		}, void: "has no final response to its first INVITE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := r
			if tc.edit != nil {
				tc.edit(&r)
			}
			fails, voids, _ := Steady(r, end.Add(tc.late))
			for _, x := range []struct {
				kind, want string
				got        []string
			}{{"fails", tc.fail, fails}, {"voids", tc.void, voids}} {
				if x.want == "" && len(x.got) > 0 || x.want != "" && !strings.Contains(strings.Join(x.got, "\n"), x.want) {
					t.Errorf("Steady() %s = %q, want %q", x.kind, x.got, x.want)
				}
			}
		})
	}
}
