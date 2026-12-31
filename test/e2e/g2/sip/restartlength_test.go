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
	"strings"
	"testing"
	"time"
)

// The restart's call lasts m09RestartLength, not m13Length, for a stop by the
// driver, for the capture and for ua-b's own clock.
func TestM09RestartLength(t *testing.T) {
	t.Parallel()
	const at = time.Minute
	for _, tc := range []struct {
		name string
		edit func(r *Run, id string)
		row  int
		want string
		why  string
	}{
		{"ua-b stopped after a minute", func(r *Run, id string) {
			*r = stops(*r, id, "ua-b", "BYE sip:ua@10.77.0.21 SIP/2.0", at)
			r.B.Stopped, r.B.Exit = r.A.SIP[3].At.Add(at), "1"
		}, 2, "void", "the driver stopped ua-b"},
		{"no sip.log of ua-a, a BYE after a minute", func(r *Run, _ string) {
			*r = lacking(byeAfter(*r, at), "ua-a/out/sip.log")
			r.A.SIP = nil
		}, 0, "fail", "BYE"},
		{"no clock of ua-b, a BYE after a minute by its own", func(r *Run, _ string) {
			t0, _, _ := established(r.A.SIP)
			*r = lacking(*r, clockRecords["ua-b"])
			r.Clock, r.B.SIP = 2*anyClock, endAt(r.B.SIP, t0.Add(at))
		}, 0, "fail", "ua-b, by its own clock: "},
	} {
		r, queries := m09P2Run(t, "restart")
		tc.edit(&r, r.callID())
		obs, _ := M09P2(r, "restart", queries)
		if got := obs[tc.row]; string(got.Result) != tc.want || !strings.Contains(fmt.Sprint(got.Reasons), tc.why) {
			t.Errorf("%s: %s %s %.600q, want %s with %q", tc.name, got.Kind, got.Result, got.Reasons, tc.want, tc.why)
		}
	}
}
