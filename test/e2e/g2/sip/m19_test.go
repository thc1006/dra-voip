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
	"cmp"
	"crypto/md5"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// m19Reqs are the NG requests that undo re-INVITEs 2 and 3 of call id, at
// at[0] and at[1]: the offer with flags and, 20 ms later, the rollback.
func m19Reqs(id, flags string, src, dst netip.AddrPort, at ...time.Time) []capture.UDP {
	var udps []capture.UDP
	for i, t := range at {
		rid := fmt.Sprintf("%x-%d-c-", md5.Sum([]byte(id)), i+2)
		udps = append(udps,
			capture.UDP{At: t, Src: src, Dst: dst, Payload: fmt.Appendf(nil, "o%d d7:command5:offer7:call-id%d:%s5:flagsl%se14:dra-request-id%d:%sroe", i, len(id), id, flags, len(rid)+2, rid)},
			capture.UDP{At: t.Add(20 * time.Millisecond), Src: src, Dst: dst, Payload: fmt.Appendf(nil, "q%d d7:command5:query7:call-id%d:%s%s14:dra-request-id%d:%srbe",
				i, len(rollbackCall+id), rollbackCall, id, len(rid)+2, rid)})
	}
	return udps
}

func TestM19RolledBack(t *testing.T) {
	h := fmt.Sprintf("%x", md5.Sum([]byte("m13")))
	at := []time.Time{testTime, testTime.Add(10 * time.Second)}
	good := m19Reqs("m13", "11:track-state", kamNG, relayNG, at...)
	restore := ngDatagram(30, kamNG, relayNG, "command", "offer", "call-id", "m13", "dra-request-id", h+"-2-c-v1-xo")
	for _, tc := range []struct {
		name          string
		udps          []capture.UDP
		want, missing string
	}{
		{"both rolled back", good, "", ""},
		{"no rollback of the second", good[:3], "", "re-INVITE 3: no query " + h + "-3-...-rb"},
		{"no offer of the first", good[1:], "", "re-INVITE 2: no offer " + h + "-2-...-ro"},
		{"no track-state", m19Reqs("m13", "5:other", kamNG, relayNG, at...),
			"re-INVITE 2: its offer has no flag track-state; re-INVITE 3: its offer has no flag track-state", ""},
		{"the rollback first", []capture.UDP{good[1], good[0], good[2], good[3]}, "re-INVITE 2: the rollback came before its offer", ""},
		{"a restore too", append(slices.Clone(good), restore), "re-INVITE 2: Kamailio restored the call's last exchange", ""},
		{"a restore, no rollback", []capture.UDP{good[0], restore, good[2], good[3]},
			"re-INVITE 2: Kamailio restored the call's last exchange", "re-INVITE 2: no query " + h + "-2-...-rb"},
	} {
		reqs, err := requests(tc.udps, kamNG.Addr(), relayNG, "m13")
		rollbacks, _ := requests(tc.udps, kamNG.Addr(), relayNG, rollbackCall+"m13")
		if err != nil {
			t.Fatal(err)
		}
		// In the order of udps, as refusals sorts by time.
		reqs = append(reqs, rollbacks...)
		slices.SortStableFunc(reqs, func(x, y ngstream.Message) int {
			at := func(m ngstream.Message) int {
				return slices.IndexFunc(tc.udps, func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), m.Cookie+" ") })
			}
			return cmp.Compare(at(x), at(y))
		})
		fails, missing, _ := rolledBack(reqs, "m13", []uint32{2, 3})
		if got, lacks := strings.Join(fails, "; "), strings.Join(missing, "; "); got != tc.want || lacks != tc.missing {
			t.Errorf("%s: got %q and missing %q, want %q and %q", tc.name, got, lacks, tc.want, tc.missing)
		}
	}
}

// m19Run returns M13's run with each refused re-INVITE rolled back, and its
// query.
func m19Run(t *testing.T) (Run, []Query) {
	t.Helper()
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = m13Logs(t)
	t0, _, _ := established(r.A.SIP)
	scripted(&r, t0, 31)
	bridged(&r, c.Legs)
	r.Epochs = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Epoch: "ep-1"}}}
	r = byeAfter(answeredAt(r, t0), m13Length)
	const id = "d1"
	r.Journals = map[string][]journal.Record{c.Relay.Name: {{Kind: journal.Request, ID: id, CallID: c.ID}, {Kind: journal.Reply, ID: id, CallID: c.ID, Result: "ok"}}}
	relay := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	del := ngDatagram(1, kamNG, relay, "command", "delete", "call-id", c.ID, "from-tag", c.Keys["from-tag"], "dra-request-id", id)
	del.At = t0.Add(m13Length + time.Second)
	r.Bridge = slices.Concat(r.Bridge, m19Reqs(c.ID, "11:track-state", kamNG, relay, t0.Add(10*time.Second), t0.Add(20*time.Second)), []capture.UDP{del})
	// Each re-INVITE reaches ua-b with the relay's address, and is refused.
	to := c.Legs.RelayForCallee.RTP
	for i, status := range []string{"488 Not Acceptable Here", "491 Request Pending"} {
		at, cseq := t0.Add(time.Duration(10*(i+1))*time.Second), fmt.Sprint(i+2, " INVITE")
		for _, u := range []capture.UDP{
			sipDatagram(5, kamSIP, uaBSIP, "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", cseq,
				fmt.Sprintf("v=0\r\no=- 1 2 IN IP4 %[1]s\r\ns=-\r\nc=IN IP4 %[1]s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\na=sendonly\r\n", to.Addr(), to.Port())),
			sipDatagram(10, uaBSIP, kamSIP, "SIP/2.0 "+status, cseq, ""),
		} {
			r.Bridge = append(r.Bridge, capture.UDP{At: at.Add(u.At.Sub(testTime)), Src: u.Src, Dst: u.Dst,
				Payload: bytes.Replace(u.Payload, []byte("m13"), []byte(c.ID), 1)})
		}
	}
	// m01 ran without gates, so its offer has no epoch.
	for i, u := range r.Bridge {
		if u.Dst == relay && bytes.Contains(u.Payload, []byte("7:command5:offer")) {
			r.Bridge[i].Payload = append(slices.Clone(u.Payload[:len(u.Payload)-1]), "15:dra-relay-epoch4:ep-1e"...)
		}
	}
	slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	reply, err := os.ReadFile(filepath.Join("testdata", "m13", "query.bencode"))
	if err != nil {
		t.Fatal(err)
	}
	return r, []Query{{relay.String(), c.ID, reply}}
}

func TestM19(t *testing.T) {
	good, queries := m19Run(t)
	if obs, _ := M19(good, queries); kinds(obs) != "m19-sip holds, m19-ng holds, m19-media holds, m19-query holds, m19-block holds" {
		t.Errorf("both rolled back: M19 %q, want every row to hold", obs)
	}
	drop(&good, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
	if obs, _ := M19(good, queries); kinds(obs) != "m19-sip holds, m19-ng fail, m19-media holds, m19-query holds, m19-block holds" {
		t.Errorf("no rollback: M19 %q, want only m19-ng to fail", obs)
	}
}

// A rollback is due within a second of ua-b's refusal.
func TestM19Due(t *testing.T) {
	reqs := m19Reqs("m13", "11:track-state", kamNG, relayNG, testTime)
	udps := []capture.UDP{reqs[0], sipDatagram(5, kamSIP, uaBSIP, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "2 INVITE", ""),
		sipDatagram(10, uaBSIP, kamSIP, "SIP/2.0 488 Not Acceptable Here", "2 INVITE", "")}
	for stop, want := range map[int][]string{1010: nil, 1011: {fmt.Sprintf("re-INVITE 2: no query %x-2-...-rb", md5.Sum([]byte("m13")))}} {
		r := Run{Bridge: udps, Stop: testTime.Add(time.Duration(stop) * time.Millisecond)}
		offer, err := requests(udps, kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatal(err)
		}
		if got := r.due(call{ID: "m13", Lacks: "no legs"}, offer, []uint32{2}, kamSIP, uaBSIP, relayNG, rolledBack); !slices.Equal(got, want) {
			t.Errorf("stopped %d ms after the offer: due %q, want %q", stop, got, want)
		}
	}
}
