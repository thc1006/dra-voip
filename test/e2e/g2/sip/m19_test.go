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
	"maps"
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
		// In the order of udps, as reinvited sorts by time.
		reqs = append(reqs, rollbacks...)
		slices.SortStableFunc(reqs, func(x, y ngstream.Message) int {
			at := func(m ngstream.Message) int {
				return slices.IndexFunc(tc.udps, func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), m.Cookie+" ") })
			}
			return cmp.Compare(at(x), at(y))
		})
		fails, missing, _ := rolledBack(reqs, "m13", []uint32{2, 3}, nil)
		if got, lacks := strings.Join(fails, "; "), strings.Join(missing, "; "); got != tc.want || lacks != tc.missing {
			t.Errorf("%s: got %q and missing %q, want %q and %q", tc.name, got, lacks, tc.want, tc.missing)
		}
	}
}

// m19Log is the relay's log of a run that rolled re-INVITEs 2 and 3 of call
// id back with these values of rolled-back.
func m19Log(id string, rolledBack ...string) string {
	log := "time=2026-12-12T12:55:00.000Z level=INFO msg=\"holding an epoch\" claim=c device=d epoch=ep-1\n"
	for i, n := range rolledBack {
		log += fmt.Sprintf("time=2026-12-12T12:56:00.000Z level=INFO msg=\"NG rollback\" request=%x-%d-c-rb rolled-back=%s rtt=310.5µs\n", md5.Sum([]byte(id)), i+2, n)
	}
	return log
}

func TestM19Gate(t *testing.T) {
	good := m19Log("m13", "1", "1")
	for _, tc := range []struct {
		name, log             string
		fails, missing, voids string
	}{
		{"both rolled back", good, "", "", ""},
		{"nothing to roll back", m19Log("m13", "1", "0"), "re-INVITE 3: RTPengine replied rolled-back 0", "", ""},
		{"no such key", m19Log("m13", "<nil>", "1"), "re-INVITE 2: RTPengine replied rolled-back <nil>", "", ""},
		{"one only", m19Log("m13", "1"), "", "the gate logged no rollback of re-INVITE 3", ""},
		{"another call's", good + m19Log("x", "0")[len(m19Log("x")):], "", "", ""},
		{"twice", good + m19Log("m13", "1")[len(m19Log("m13")):], "re-INVITE 2: the gate sent a second rollback", "", ""},
		{"cut", good[:len(good)-1], "", "", "without a newline"},
		{"rotated", good[len(m19Log("m13")):], "", "", "does not begin with the call's epoch ep-1"},
		{"another epoch", strings.Replace(good, "ep-1", "ep-2", 1), "", "", "does not begin with the call's epoch ep-1"},
	} {
		fails, missing, voids, _ := RelayLog{Log: tc.log}.rollbacks("m13", "ep-1", []uint32{2, 3}, "1")
		got := strings.Join(voids, "; ")
		if strings.Join(fails, "; ") != tc.fails || strings.Join(missing, "; ") != tc.missing || !strings.Contains(got, tc.voids) || (got == "") != (tc.voids == "") {
			t.Errorf("%s: fails %q, missing %q, voids %q; want %q, %q, %q", tc.name, fails, missing, voids, tc.fails, tc.missing, tc.voids)
		}
	}
	_, _, _, notes := RelayLog{Log: m19Log("m13", "1", "0")}.rollbacks("m13", "ep-1", []uint32{2, 3}, "1")
	if want := []string{"re-INVITE 2: rolled-back 1 in 310.5µs", "re-INVITE 3: rolled-back 0 in 310.5µs", "the relay's rollbacks: 1 with rolled-back 1, 1 with 0"}; !slices.Equal(notes, want) {
		t.Errorf("notes %q, want %q", notes, want)
	}
}

// m19Run returns M13's run with each refused re-INVITE rolled back, its
// query and its relay's image and log.
func m19Run(t *testing.T) (Run, []Query, RelayLog) {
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
	return r, []Query{{Relay: relay.String(), CallID: c.ID, Reply: reply}}, RelayLog{Image: "localhost/dra-voip/rtpengine-26.3@sha256:e3", Log: m19Log(c.ID, "1", "1")}
}

func TestM19(t *testing.T) {
	t.Parallel()
	good, queries, relay := m19Run(t)
	id := queries[0].CallID
	for _, tc := range []struct {
		name string
		edit func(*Run, *RelayLog)
		want string // m19-ng, m19-gate and m19-image
	}{
		{"both rolled back", func(*Run, *RelayLog) {}, "holds holds holds"},
		{"nothing to roll back", func(_ *Run, l *RelayLog) { l.Log = m19Log(id, "1", "0") }, "holds fail holds"},
		{"a rollback not logged", func(_ *Run, l *RelayLog) { l.Log = m19Log(id, "1") }, "holds fail holds"},
		{"no rollback", func(r *Run, l *RelayLog) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
			l.Log = m19Log(id)
		}, "fail fail holds"},
		{"no log", func(r *Run, l *RelayLog) { l.Log, r.Unread = "", map[string]string{"relay.log": "missing or empty"} }, "holds void holds"},
		{"a cut log with a failed rollback", func(_ *Run, l *RelayLog) { l.Log = m19Log(id, "0") + "time=" }, "holds fail holds"},
		{"no Pod", func(r *Run, l *RelayLog) {
			l.Image, r.Unread = "", map[string]string{"relay-pod.json": "missing or empty"}
		}, "holds holds void"},
	} {
		r, l := good, relay
		r.Bridge = slices.Clone(good.Bridge)
		tc.edit(&r, &l)
		obs, _ := M19(r, queries, l)
		if got := fmt.Sprint(obs[1].Result, " ", obs[5].Result, " ", obs[6].Result); got != tc.want {
			t.Errorf("%s: M19 %s, want %s: %q", tc.name, got, tc.want, obs)
		}
		if obs[0].Result != "holds" || obs[2].Result != "holds" || obs[3].Result != "holds" || obs[4].Result != "holds" {
			t.Errorf("%s: M19 %s, want the call's other rows to hold", tc.name, kinds(obs))
		}
	}
	// RTPengine 26.0 has no rollback, and the rest is judged all the same.
	relay.Image, relay.Log = "localhost/dra-voip/rtpengine@sha256:ee", m19Log(id, "0")
	restored, early, quarantined := good, good, good
	restored.Bridge = slices.Clone(good.Bridge)
	drop(&restored, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
	del := good.Bridge[slices.IndexFunc(good.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("7:command6:delete")) })]
	del.At, del.Payload = del.At.Add(-15*time.Second), append([]byte("x"), del.Payload...)
	early.Bridge = append(slices.Clone(good.Bridge), del)
	slices.SortStableFunc(early.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	quarantined.Epochs = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Epoch: "ep-1", Block: "block-1"}}}
	quarantined.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "block-1"}}}
	// After a refused rollback Kamailio restores the call.
	unanswered := good
	prefix := requestPrefix(id, 2)
	for i, cmd := range []string{"offer", "answer"} {
		q := ngDatagram(0, kamNG, netip.MustParseAddrPort(queries[0].Relay), "command", cmd, "call-id", id, "dra-request-id", prefix+"c-v1-x"+cmd[:1])
		q.At = del.At.Add(-5*time.Second + time.Duration(i)*time.Millisecond)
		unanswered.Bridge = append(slices.Clone(unanswered.Bridge), q)
	}
	slices.SortStableFunc(unanswered.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	refused := unanswered
	refused.Journals = maps.Clone(good.Journals)
	for name := range refused.Journals {
		refused.Journals[name] = append(slices.Clone(refused.Journals[name]), journal.Record{Kind: journal.Reply, ID: prefix + "c-v1-xo", CallID: id, Result: "error"})
	}
	for _, tc := range []struct {
		name string
		run  Run
		want string
	}{
		{"a refused rollback", good, "holds void holds holds holds void void"},
		{"no rollback", restored, "holds void holds holds holds void void"},
		{"a restore without a reply", unanswered, "holds void holds holds holds void void"},
		{"a refused restore", refused, "holds void holds holds holds void void"},
		{"a delete before the BYE", early, "holds fail holds holds holds void void"},
		{"a quarantined block", quarantined, "holds void holds holds fail void void"},
	} {
		if obs, _ := M19(tc.run, queries, relay); resultsOf(obs) != tc.want {
			t.Errorf("RTPengine 26.0, %s: M19 %s, want %s: %q", tc.name, resultsOf(obs), tc.want, obs)
		}
	}
}

// m19MixedRun is ng15Run with the flag track-state, on a relay with
// RTPengine 26.0.
func m19MixedRun(t *testing.T) (Run, []Query, RelayLog) {
	t.Helper()
	r, queries, _ := ng15Run(t)
	for i, u := range r.Bridge {
		r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("5:other"), []byte("11:track-state"), 1)
	}
	return r, queries, RelayLog{Image: "localhost/dra-voip/rtpengine@sha256:ee"}
}

func TestM19Mixed(t *testing.T) {
	t.Parallel()
	good, queries, relay := m19MixedRun(t)
	has := func(s string) func(capture.UDP) bool {
		return func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(s)) }
	}
	const other = "localhost/dra-voip/rtpengine-26.3@sha256:e3"
	for _, tc := range []struct {
		name string
		edit func(*Run, *RelayLog)
		ng   string
		why  string // of m19-ng
		img  string
	}{
		{"refused and restored", func(*Run, *RelayLog) {}, "holds", "", "holds"},
		{"no restore", func(r *Run, _ *RelayLog) { drop(r, has("-v1-x")) }, "fail", "re-INVITE 2: no offer ", "holds"},
		{"no rollback", func(r *Run, _ *RelayLog) { drop(r, has("-rbe")) }, "fail", "re-INVITE 2: no query ", "holds"},
		{"no track-state", func(r *Run, _ *RelayLog) {
			for i, u := range r.Bridge {
				r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("track-state"), []byte("other-state"), 1)
			}
		}, "fail", "re-INVITE 2: its offer has no flag track-state", "holds"},
		{"the restore first", func(r *Run, _ *RelayLog) {
			for i, u := range r.Bridge {
				if has("-rbe")(u) {
					r.Bridge[i].At = u.At.Add(25 * time.Millisecond)
				}
			}
			slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		}, "fail", "re-INVITE 2: the restore came before the rollback", "holds"},
		{"another SDP restored", func(r *Run, _ *RelayLog) {
			i := slices.IndexFunc(r.Bridge, has("-v1-xo"))
			r.Bridge[i].Payload = bytes.Replace(r.Bridge[i].Payload, []byte("m=audio"), []byte("m=video"), 1)
		}, "fail", "the restore's offer has not the SDP", "holds"},
		{"RTPengine 26.3", func(_ *Run, l *RelayLog) { l.Image = other }, "void", "not RTPengine 26.0", "void"},
		{"RTPengine 26.3, a delete before the BYE", func(r *Run, l *RelayLog) {
			del := r.Bridge[slices.IndexFunc(r.Bridge, has("7:command6:delete"))]
			del.At, del.Payload = del.At.Add(-15*time.Second), append([]byte("x"), del.Payload...)
			r.Bridge = append(r.Bridge, del)
			slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
			l.Image = other
		}, "fail", "delete", "void"},
		{"no Pod, no restore", func(r *Run, l *RelayLog) {
			drop(r, has("-v1-x"))
			l.Image, r.Unread = "", map[string]string{"relay-pod.json": "missing or empty"}
		}, "fail", "re-INVITE 2: no offer ", "void"},
	} {
		r, l := good, relay
		r.Bridge = slices.Clone(good.Bridge)
		tc.edit(&r, &l)
		obs, _ := M19Mixed(r, queries, l)
		if want := fmt.Sprintf("holds %s holds holds holds %s", tc.ng, tc.img); resultsOf(obs) != want || !strings.Contains(fmt.Sprint(obs[1].Reasons), tc.why) {
			t.Errorf("%s: M19Mixed %s, want %s for %q: %q", tc.name, resultsOf(obs), want, tc.why, obs)
		}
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
		if got := r.due(call{ID: "m13", Lacks: "no legs"}, offer, []uint32{2}, nil, kamSIP, uaBSIP, relayNG, rolledBack); !slices.Equal(got, want) {
			t.Errorf("stopped %d ms after the offer: due %q, want %q", stop, got, want)
		}
	}
}

func TestReadRelay(t *testing.T) {
	const pod = `{"spec": {"containers": [{"name": "x", "image": "other"}, {"name": "relay", "image": "localhost/dra-voip/rtpengine-26.3@sha256:e3"}]}}`
	for _, tc := range []struct {
		name, pod, log string
		want           RelayLog
		unread         string // what is unread, sorted
	}{
		{"both", pod, "a\n", RelayLog{Image: "localhost/dra-voip/rtpengine-26.3@sha256:e3", Log: "a\n"}, ""},
		{"neither", "", "", RelayLog{}, "relay-pod.json relay.log"},
		{"a cut Pod", pod[:40], "a\n", RelayLog{Log: "a\n"}, "relay-pod.json"},
		{"another Pod", `{"spec": {"containers": [{"name": "x"}]}}`, "a\n", RelayLog{Log: "a\n"}, "relay-pod.json"},
	} {
		dir, unread := t.TempDir(), map[string]string{}
		for name, s := range map[string]string{"relay-pod.json": tc.pod, "relay.log": tc.log} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := readRelay(dir, unread)
		if names := strings.Join(slices.Sorted(maps.Keys(unread)), " "); got != tc.want || names != tc.unread {
			t.Errorf("%s: %+v, unread %q; want %+v, %q", tc.name, got, names, tc.want, tc.unread)
		}
	}
}
