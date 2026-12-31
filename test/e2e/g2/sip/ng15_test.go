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
	"crypto/md5"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// ng15Run returns M19's run with no flag track-state in the re-INVITEs'
// offers and, 40 ms after each, the restore of the call's first exchange,
// which the relay accepts.
func ng15Run(t *testing.T) (Run, []Query, RelayLog) {
	t.Helper()
	r, queries, relay := m19Run(t)
	id, gate := queries[0].CallID, netip.MustParseAddrPort(queries[0].Relay)
	reqs, err := requests(r.Bridge, kamNG.Addr(), gate, id)
	if err != nil {
		t.Fatal(err)
	}
	var offer, answer string
	var from, to string
	for _, q := range slices.Backward(reqs) {
		switch ngString(q, "command") {
		case "offer":
			offer = ngString(q, "sdp")
		case "answer":
			answer, from, to = ngString(q, "sdp"), ngString(q, "from-tag"), ngString(q, "to-tag")
		}
	}
	var restores []capture.UDP
	name := slices.Collect(maps.Keys(r.Journals))[0]
	for i, u := range r.Bridge {
		if !bytes.Contains(u.Payload, []byte("11:track-state")) {
			continue
		}
		r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("11:track-state"), []byte("5:other"), 1)
		n := len(restores)/2 + 2
		rid := fmt.Sprintf("%x-%d-c-v1-", md5.Sum([]byte(id)), n)
		for j, s := range [][3]string{{"offer", "xo", offer}, {"answer", "xa", answer}} {
			d := ngDatagram(100*n+j, kamNG, gate, "command", s[0], "call-id", id, "from-tag", from, "to-tag", to, "sdp", s[2], "dra-request-id", rid+s[1])
			d.At = u.At.Add(time.Duration(40+10*j) * time.Millisecond)
			restores = append(restores, d)
			r.Journals[name] = append(r.Journals[name], journal.Record{Kind: journal.Reply, ID: rid + s[1], CallID: id, Result: "ok"})
		}
	}
	r.Bridge = append(r.Bridge, restores...)
	slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	relay.Log = m19Log(id, "0", "0")
	return r, queries, relay
}

func TestNG15(t *testing.T) {
	t.Parallel()
	good, queries, relay := ng15Run(t)
	id := queries[0].CallID
	without := func(s string) func(*Run, *RelayLog) {
		return func(r *Run, _ *RelayLog) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(s)) })
		}
	}
	// moved shifts the first re-INVITE's rollback by d.
	moved := func(d time.Duration) func(*Run, *RelayLog) {
		return func(r *Run, _ *RelayLog) {
			for i, u := range r.Bridge {
				if bytes.Contains(u.Payload, []byte("-2-c-rb")) {
					r.Bridge[i].At = u.At.Add(d)
				}
			}
			slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*Run, *RelayLog)
		want string // ng15-ng, ng15-gate and ng15-image
	}{
		{"both restored", func(*Run, *RelayLog) {}, "holds holds holds"},
		{"no restore", without("-3-c-v1-x"), "fail holds holds"},
		{"no rollback", without(rollbackCall), "fail holds holds"},
		{"the restore before the rollback", moved(25 * time.Millisecond), "fail holds holds"},
		{"the rollback before the offer", moved(-25 * time.Millisecond), "fail holds holds"},
		{"rolled back without a checkpoint", func(_ *Run, l *RelayLog) { l.Log = m19Log(id, "0", "1") }, "holds fail holds"},
		{"a cut log", func(_ *Run, l *RelayLog) { l.Log = l.Log[:len(l.Log)-1] }, "holds void holds"},
		{"a cut log with a rollback", func(_ *Run, l *RelayLog) { l.Log = m19Log(id, "1") + "time=" }, "holds fail holds"},
		{"no log", func(r *Run, l *RelayLog) { l.Log, r.Unread = "", map[string]string{"relay.log": "missing or empty"} }, "holds void holds"},
		{"another RTPengine", func(_ *Run, l *RelayLog) { l.Image = "localhost/dra-voip/rtpengine@sha256:ee" }, "void void void"},
		{"track-state still on", func(r *Run, _ *RelayLog) {
			for i, u := range r.Bridge {
				r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("5:other"), []byte("11:track-state"), 1)
			}
		}, "void void void"},
	} {
		r, l := good, relay
		r.Bridge = slices.Clone(good.Bridge)
		tc.edit(&r, &l)
		obs, _ := NG15(r, queries, l)
		if got := fmt.Sprint(obs[1].Result, " ", obs[5].Result, " ", obs[6].Result); got != tc.want {
			t.Errorf("%s: NG15 %s, want %s: %q", tc.name, got, tc.want, obs)
		}
		if obs[0].Result != "holds" || obs[2].Result != "holds" || obs[3].Result != "holds" || obs[4].Result != "holds" {
			t.Errorf("%s: NG15 %s, want the call's other rows to hold", tc.name, kinds(obs))
		}
	}
}
