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
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// ng15KilledRun returns M19's run up to its second re-INVITE, with no NG
// reply once the relay is killed, 5 ms after the offer of the first one.
func ng15KilledRun(t *testing.T) (r Run, k Kill, log, id string) {
	t.Helper()
	r, queries, _ := m19Run(t)
	id = queries[0].CallID
	_, offer := r.offers()
	k = Kill{Comm: "rtpengine", Alive: true, From: offer.Add(5 * time.Millisecond), To: offer.Add(6 * time.Millisecond)}
	drop(&r, func(u capture.UDP) bool {
		return bytes.Contains(u.Payload, []byte("CSeq: 3 INVITE")) || bytes.Contains(u.Payload, []byte("-3-c-")) ||
			u.At.After(k.To) && u.Src.String() == queries[0].Relay
	})
	for i, u := range r.Bridge {
		if bytes.Contains(u.Payload, []byte(rollbackCall)) {
			r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("14:dra-request-id"), []byte("15:dra-relay-epoch4:ep-114:dra-request-id"), 1)
		}
	}
	for _, ua := range []*UA{&r.A, &r.B} {
		ua.SIP = slices.DeleteFunc(slices.Clone(ua.SIP), func(l SIPLine) bool { return l.CSeq == 3 && l.Method != "BYE" })
	}
	_, _, c := r.setUp(m13Length)
	log = "0(1) INFO: <script>: G2-READY\n" + unknownLine(c.Relay.SetID, id)
	return r, k, log, id
}

func unknownLine(set int, id string) string {
	return fmt.Sprintf(" 7(12) ERROR: <script>: G2-RESTORE-UNKNOWN rc=-6 set=%d ci=%s\n", set, id)
}

func TestNG15Killed(t *testing.T) {
	good, kill, log, id := ng15KilledRun(t)
	_, _, c := good.setUp(m13Length)
	for _, tc := range []struct {
		name string
		edit func(*Run, *Kill, *string)
		want string // ng, unknown and precondition
	}{
		{"no reply", func(*Run, *Kill, *string) {}, "holds holds holds"},
		{"no rollback", func(r *Run, _ *Kill, _ *string) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
		}, "fail holds holds"},
		{"no rollback in a cut capture", func(r *Run, _ *Kill, _ *string) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
			r.BridgeStderr = ""
		}, "void holds holds"},
		{"no rollback due", func(r *Run, _ *Kill, _ *string) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
			r.B.SIP = slices.DeleteFunc(slices.Clone(r.B.SIP), func(l SIPLine) bool { return l.Status == 488 })
		}, "fail holds void"},
		{"another epoch", func(r *Run, _ *Kill, _ *string) {
			for i, u := range r.Bridge {
				if bytes.Contains(u.Payload, []byte(rollbackCall)) {
					r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("4:ep-1"), []byte("4:ep-2"), 1)
				}
			}
		}, "fail holds holds"},
		{"another claim", func(r *Run, _ *Kill, _ *string) {
			for i, u := range r.Bridge {
				r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("15:dra-relay-epoch4:ep-114:dra-request-id"), []byte("13:dra-claim-uid7:claim-215:dra-relay-epoch4:ep-114:dra-request-id"), 1)
			}
		}, "fail holds holds"},
		{"an answer", func(r *Run, k *Kill, _ *string) {
			i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
			q := r.Bridge[i]
			r.Bridge = append(r.Bridge, capture.UDP{At: k.To.Add(time.Second), Src: q.Dst, Dst: q.Src, Payload: []byte("0 d6:result2:oke")})
		}, "fail holds holds"},
		{"a restore", func(r *Run, _ *Kill, _ *string) {
			for i, u := range r.Bridge {
				if bytes.Contains(u.Payload, []byte("-2-c-ro")) {
					u.Payload = append([]byte("x"), bytes.Replace(u.Payload, []byte("-2-c-ro"), []byte("-2-c-xo"), 1)...)
					r.Bridge = slices.Insert(r.Bridge, i+1, u)
					return
				}
			}
		}, "fail holds holds"},
		{"no line", func(_ *Run, _ *Kill, log *string) { *log = "<script>: G2-READY\n" }, "holds fail holds"},
		{"a refusal", func(_ *Run, _ *Kill, log *string) {
			*log = "<script>: G4-ROLLBACK-REFUSED set=1 ci=" + id + "\n" + *log
		}, "holds fail holds"},
		{"two lines", func(_ *Run, _ *Kill, log *string) { *log += unknownLine(c.Relay.SetID, id) }, "holds fail holds"},
		{"another call's line", func(_ *Run, _ *Kill, log *string) { *log += unknownLine(c.Relay.SetID, "other") }, "holds holds holds"},
		{"another set", func(_ *Run, _ *Kill, log *string) {
			*log = strings.Replace(*log, fmt.Sprintf("set=%d ", c.Relay.SetID), "set=99 ", 1)
		}, "holds fail holds"},
		{"no line in a cut log", func(r *Run, _ *Kill, log *string) {
			*log, r.Unread = "", map[string]string{kamailioLog: "the log is empty"}
		}, "holds void holds"},
		{"gone before", func(_ *Run, k *Kill, _ *string) { k.Alive = false }, "holds holds void"},
		{"killed before the offer", func(_ *Run, k *Kill, _ *string) { k.From = k.From.Add(-time.Second) }, "holds holds void"},
		{"killed after the rollback", func(_ *Run, k *Kill, _ *string) { k.To = k.To.Add(time.Second) }, "holds holds void"},
		{"no record of the kill", func(r *Run, _ *Kill, _ *string) { r.Unread = map[string]string{killFile: "missing"} }, "holds holds void"},
	} {
		r, k, l := good, kill, log
		r.Bridge = slices.Clone(good.Bridge)
		tc.edit(&r, &k, &l)
		obs, _ := NG15Killed(r, k, l)
		var got []string
		for _, o := range obs {
			got = append(got, string(o.Result))
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %q, want %s: %q", tc.name, got, tc.want, obs)
		}
	}
}
