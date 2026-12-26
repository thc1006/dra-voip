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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// ua-b's own clock shows a BYE that came too early.
func TestOwnBYE(t *testing.T) {
	r, _ := ng13Run(t)
	early := func(u *UA, by time.Duration) {
		u.SIP = slices.Clone(u.SIP)
		i := slices.IndexFunc(u.SIP, func(l SIPLine) bool { return l.Status == 0 && l.Method == "BYE" })
		u.SIP[i].At = u.SIP[i].At.Add(-by)
	}
	const own = "ua-b, by its own clock: the BYE at "
	for _, tc := range []struct {
		name string
		edit func(r *Run)
		want string
		why  string
	}{
		{"a good run", func(*Run) {}, "void", ""},
		{"a BYE at ua-b after 20 s", func(r *Run) { early(&r.B, 10*time.Second) }, "fail", own},
		{"a BYE at ua-b half a second early", func(r *Run) { early(&r.B, 500*time.Millisecond) }, "void", ""},
		{"a BYE of ua-a after 20 s", func(r *Run) { early(&r.A, 10*time.Second) }, "fail", "ua-a: the BYE at "},
		{"re-INVITE 3 at ua-b", func(r *Run) {
			r.B.SIP = append(slices.Clone(r.B.SIP), SIPLine{Start: "INVITE", CSeq: 3, Method: "INVITE"})
		}, "fail", "re-INVITE 3 reached ua-b"},
		{"a broken sip.log of ua-b with a later copy of its 200", func(r *Run) {
			r.Unread["ua-b/out/sip.log"] = "line 3: broken"
			r.B.SIP = slices.Clone(r.B.SIP)
			r.B.SIP[2].At = r.B.SIP[2].At.Add(3 * time.Second)
		}, "void", ""},
	} {
		for record, apart := range map[string]time.Duration{"clock/probe-ua-1.txt": time.Hour, "clock/probe-ua-2.txt": -time.Hour} {
			run := r
			run.Clock, run.Unread = anyClock, map[string]string{record: "missing or empty"}
			tc.edit(&run)
			run.B.SIP = slices.Clone(run.B.SIP)
			for i := range run.B.SIP {
				run.B.SIP[i].At = run.B.SIP[i].At.Add(apart)
			}
			obs, _ := NG13(run)
			if why := fmt.Sprint(obs[0].Reasons); string(obs[0].Result) != tc.want || !strings.Contains(why, tc.why) || !strings.Contains(why, record+": missing or empty") {
				t.Errorf("%s without %s: ng13-sip %s %s, want %s for %q beside the record", tc.name, record, obs[0].Result, why, tc.want, tc.why)
			}
			// The logs are not M13's, so m13-sip fails for more.
			m13, _ := M13(run, nil)
			if why := fmt.Sprint(m13[0].Reasons); strings.Contains(why, own) != (tc.why == own) || !strings.Contains(why, record+": missing or empty") {
				t.Errorf("%s without %s: m13-sip %s, want %q in it: %t, and the record", tc.name, record, why, own, tc.why == own)
			}
		}
	}
}
