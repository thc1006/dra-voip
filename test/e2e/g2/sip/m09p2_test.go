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
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// m09P2Run returns a run of variant of M09's codec change that holds, with a
// re-INVITE every 4 s and a query 2 s after each.
func m09P2Run(t *testing.T, variant string) (Run, []Query) {
	t.Helper()
	reply, err := os.ReadFile(filepath.Join("testdata", "m13", "query.bencode"))
	if err != nil {
		t.Fatal(err)
	}
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = m13Logs(t)
	t0, _, _ := established(r.A.SIP)
	b, _ := r.Topology.UA("ua-b")
	bSIP := netip.AddrPortFrom(b.IP, r.Topology.SIPPort)
	relay := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	codes := m09P2Codes[variant]
	var added []capture.UDP
	sip := func(at time.Time, src, dst netip.AddrPort, start, method string, cseq int, body string) {
		m := sipua.Msg{Start: start, Body: body, Hdrs: [][2]string{{"call-id", c.ID}, {"to", "<sip:ua-b@10.77.0.22>;tag=b"}, {"cseq", fmt.Sprint(cseq, " ", method)}}}
		added = append(added, capture.UDP{At: at, Src: src, Dst: dst, Payload: m.Bytes()})
	}
	ng := func(at time.Time, cmd, id, sdp string) {
		u := ngDatagram(int(at.Sub(testTime).Milliseconds()), kamNG, relay, "command", cmd, "call-id", c.ID, "from-tag", "a", "to-tag", "b", "sdp", sdp, "dra-request-id", id)
		u.At = at
		added = append(added, u)
	}
	length := m13Length
	if variant == "restart" {
		length = m09RestartLength
	}
	scripted(&r, t0, int(length.Seconds())+1)
	var reA, reB []SIPLine
	var queries []Query
	journaled := []journal.Record{{Kind: journal.Request, ID: "d1", CallID: c.ID}, {Kind: journal.Reply, ID: "d1", CallID: c.ID, Result: "ok"}}
	restore := func(at time.Time, cmd, id, sdp string) {
		ng(at, cmd, id, sdp)
		journaled = append(journaled, journal.Record{Kind: journal.Reply, ID: id, CallID: c.ID, Result: "ok"})
	}
	for i, code := range codes {
		at, cseq := t0.Add(time.Duration(4*(i+1))*time.Second), i+2
		id := fmt.Sprintf("%x-%d-", md5.Sum([]byte(c.ID)), cseq)
		pcma := variant != "change" || i == 0
		sdp := func(l netip.AddrPort) string {
			pt := 0
			if i == 0 {
				pt = 8
			}
			return fmt.Sprintf("v=0\r\nc=IN IP4 %s\r\nm=audio %d RTP/AVP %d\r\n", l.Addr(), l.Port(), pt)
		}
		line := func(ms int, sent bool, start string, status int, method string) {
			l := SIPLine{At: at.Add(time.Duration(ms) * time.Millisecond), Sent: sent, Start: start, Status: status, CSeq: uint32(cseq), Method: method}
			reA = append(reA, l)
			src, dst := uaASIP, kamSIP
			if !sent {
				src, dst = dst, src
			}
			body := ""
			if status == 0 && method == "INVITE" {
				body = sdp(c.Legs.Caller.RTP)
			}
			sip(l.At, src, dst, start, method, cseq, body)
			l.Sent = !sent
			reB = append(reB, l)
		}
		const invite, cancel = "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", "CANCEL sip:ua-b@10.77.0.22:5060 SIP/2.0"
		line(0, true, invite, 0, "INVITE")
		ng(at.Add(time.Millisecond), "offer", id+"c-ro", fmt.Sprint("a", cseq))
		sip(at.Add(2*time.Millisecond), kamSIP, bSIP, invite, "INVITE", cseq, sdp(c.Legs.RelayForCallee.RTP))
		sip(at.Add(3*time.Millisecond), bSIP, kamSIP, "SIP/2.0 100 Trying", "INVITE", cseq, "")
		if code == 487 {
			line(10, true, cancel, 0, "CANCEL")
			sip(at.Add(11*time.Millisecond), kamSIP, bSIP, cancel, "CANCEL", cseq, "")
			line(12, false, "SIP/2.0 200 OK", 200, "CANCEL")
		}
		if code == 200 {
			ng(at.Add(15*time.Millisecond), "answer", id+"tb-a", fmt.Sprint("b", cseq))
		} else {
			restore(at.Add(15*time.Millisecond), "offer", id+"c-v2-xo", "a2")
			restore(at.Add(16*time.Millisecond), "answer", id+"c-v2-xa", "b2")
		}
		line(20, false, fmt.Sprintf("SIP/2.0 %d Answer", code), code, "INVITE")
		line(21, true, "ACK sip:ua-b@10.77.0.22:5060 SIP/2.0", 0, "ACK")
		q := Query{Relay: relay.String(), CallID: c.ID, Reply: reply, At: at.Add(2 * time.Second)}
		if pcma {
			q.Reply = bytes.ReplaceAll(reply, []byte("PCMU"), []byte("PCMA"))
		}
		queries = append(queries, q)
		for _, ps := range [][]Packet{r.A.Out, r.A.In, r.B.Out, r.B.In} {
			for k := range ps {
				if !ps[k].At.Before(at.Add(20 * time.Millisecond)) {
					ps[k].PT = 0
					if pcma {
						ps[k].PT = 8
					}
				}
			}
		}
	}
	for _, ua := range []struct {
		lines *[]SIPLine
		re    []SIPLine
	}{{&r.A.SIP, reA}, {&r.B.SIP, reB}} {
		first := slices.IndexFunc(*ua.lines, func(l SIPLine) bool { return l.CSeq == 2 })
		bye := slices.IndexFunc(*ua.lines, func(l SIPLine) bool { return l.Method == "BYE" })
		*ua.lines = slices.Concat((*ua.lines)[:first], ua.re, (*ua.lines)[bye:])
		for k := first + len(ua.re); k < len(*ua.lines); k++ {
			(*ua.lines)[k].At = (*ua.lines)[k].At.Add(length - m13Length)
		}
	}
	bridged(&r, c.Legs)
	r.Epochs = []v1alpha1.RelayEpoch{{}}
	r = byeAfter(answeredAt(r, t0), length)
	ng(t0.Add(length+time.Second), "delete", "d1", "")
	r.Bridge = append(r.Bridge, added...)
	slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	r.Journals = map[string][]journal.Record{c.Relay.Name: journaled}
	return r, queries
}

func TestReadM09P2Variant(t *testing.T) {
	if _, _, err := ReadM09P2(t.TempDir(), "", "", "run-2"); err == nil || err.Error() != `M09 has no variant "run-2"` {
		t.Errorf("ReadM09P2 of run-2 = %v, want no such variant", err)
	}
}

// Without a whole restart.json and a capture, m09-restart is void.
func TestReadM09P2Restart(t *testing.T) {
	const whole = `{"before": "1-a", "after": "2-b", "from": "2026-12-25T00:00:15Z", "to": "2026-12-25T00:00:25Z"}`
	for _, tc := range []struct{ name, file, want string }{
		{"empty", "", "restart.json: missing or empty"},
		{"cut", whole[:40], "restart.json: unexpected end of JSON input"},
		{"whole, but no capture", whole, "capture/bridge.pcap: missing or empty"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "restart.json"), []byte(tc.file), 0o644); err != nil {
			t.Fatal(err)
		}
		obs, _, err := ReadM09P2(dir, "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae", "g0b", "restart")
		if err != nil {
			t.Fatal(err)
		}
		if got := obs[len(obs)-1]; got.Kind != "m09-restart" || got.Result != "void" || !strings.Contains(fmt.Sprint(got.Reasons), tc.want) {
			t.Errorf("%s: %s %s %q, want m09-restart void with %q", tc.name, got.Kind, got.Result, got.Reasons, tc.want)
		}
	}
}

// kamailioPod is a list of Kamailio's Pod uid, whose container kamailio
// restarted n times and whose executor did 3 times.
func kamailioPod(uid string, n int) string {
	return fmt.Sprintf(`{"items": [{"metadata": {"uid": %q, "name": "kamailio-1"}, "status": {"containerStatuses": [{"name": "executor", "restartCount": 3}, {"name": "kamailio", "restartCount": %d}]}}]}`, uid, n)
}

// Kamailio has to keep its incarnation but for the driver's restart.
func TestReadM09P2Incarnation(t *testing.T) {
	// As kamcmd 6.1.6 prints it.
	boot := func(inc string) string {
		return "{\n\titem: {\n\t\tname: boot\n\t\tvalue: " + inc + "\n\t\tflags: 2\n\t\texpire: NEVER\n\t}\n}\n"
	}
	const planned = `{"before": "1-a", "after": "2-b", "from": "2026-12-25T00:00:15Z", "to": "2026-12-25T00:00:25Z"}`
	for _, tc := range []struct{ name, variant, before, after, restart, result, want string }{
		{"the change", "change", boot("1-a"), boot("1-a"), "", "holds", ""},
		{"a restart in the change", "change", boot("1-a"), boot("2-b"), "", "fail", `was "1-a" and then "2-b"`},
		{"a restart in the refusals", "refused", boot("1-a"), boot("2-b"), "", "fail", `was "1-a" and then "2-b"`},
		{"none read before", "change", "", boot("1-a"), "", "void", "kamailio-boot-before.txt: missing or empty"},
		{"none read after", "refused", boot("1-a"), "", "", "void", "kamailio-boot-after.txt: missing or empty"},
		{"cut in the value", "change", boot("1-a"), "{\n\titem: {\n\t\tname: boot\n\t\tvalue: 1", "", "void", "kamailio-boot-after.txt: no incarnation"},
		{"cut before the value", "change", boot("1-a"), boot("1-a")[:20], "", "void", "kamailio-boot-after.txt: no incarnation"},
		{"the driver's restart", "restart", boot("1-a"), boot("2-b"), planned, "holds", ""},
		{"one before the driver's", "restart", boot("0-z"), boot("2-b"), planned, "fail", `was "0-z" and then "1-a"`},
		{"one after the driver's", "restart", boot("1-a"), boot("3-c"), planned, "fail", `was "2-b" and then "3-c"`},
		{"one before a restart not seen to end", "restart", boot("0-z"), boot("2-b"), `{"before": "1-a"}`, "fail", `was "" and then "2-b"`},
		{"no restart.json", "restart", boot("1-a"), boot("2-b"), "", "void", "restart.json: missing or empty"},
	} {
		dir := t.TempDir()
		last := kamailioPod("p1", 0)
		if tc.variant == "restart" {
			last = kamailioPod("p1", 1)
		}
		for name, b := range map[string]string{"kamailio-boot-before.txt": tc.before, "kamailio-boot-after.txt": tc.after, "restart.json": tc.restart,
			"kamailio-pods-before.json": kamailioPod("p1", 0), "kamailio-pods-after.json": last} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, _, err := ReadM09P2(dir, "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae", "g0b", tc.variant)
		if err != nil {
			t.Fatal(err)
		}
		if got := obs[5]; got.Kind != "m09-incarnation" || string(got.Result) != tc.result || !strings.Contains(fmt.Sprint(got.Reasons), tc.want) {
			t.Errorf("%s: %s %s %q, want m09-incarnation %s with %q", tc.name, got.Kind, got.Result, got.Reasons, tc.result, tc.want)
		}
	}
}

// Kamailio's container has to restart only for the driver, whatever its
// incarnations before and after are.
func TestReadM09P2Restarts(t *testing.T) {
	const same = "{\n\titem: {\n\t\tname: boot\n\t\tvalue: 1-a\n\t}\n}\n"
	const planned = `{"before": "1-a", "after": "2-b", "from": "2026-12-25T00:00:15Z", "to": "2026-12-25T00:00:25Z"}`
	one := kamailioPod("p1", 1)
	for _, tc := range []struct{ name, variant, before, after, result, want string }{
		{"none in the change", "change", one, one, "holds", ""},
		{"one in the change", "change", one, kamailioPod("p1", 2), "fail", "went from map[p1:1] to map[p1:2], want map[p1:1]"},
		{"another Pod in the refusals", "refused", one, kamailioPod("p2", 1), "fail", "went from map[p1:1] to map[p2:1], want map[p1:1]"},
		{"the driver's", "restart", one, kamailioPod("p1", 2), "holds", ""},
		{"two", "restart", one, kamailioPod("p1", 3), "fail", "went from map[p1:1] to map[p1:3], want map[p1:2]"},
		{"another Pod in the restart", "restart", one, kamailioPod("p2", 2), "fail", "want map[p1:2]"},
		{"not the driver's", "restart", one, one, "void", "did not restart for the driver"},
		{"none read before", "change", "", one, "void", "kamailio-pods-before.json: missing or empty"},
		{"none read after", "restart", one, "", "void", "kamailio-pods-after.json: missing or empty"},
		{"no Pod", "change", one, `{"items": []}`, "void", "kamailio-pods-after.json: no Pod of Kamailio"},
		{"no status", "refused", one, `{"items": [{"metadata": {"uid": "p1", "name": "kamailio-1"}}]}`, "void", "no status of the container kamailio in Pod kamailio-1"},
	} {
		dir := t.TempDir()
		after := same
		if tc.variant == "restart" {
			after = strings.Replace(same, "1-a", "2-b", 1)
		}
		for name, b := range map[string]string{"kamailio-boot-before.txt": same, "kamailio-boot-after.txt": after, "restart.json": planned,
			"kamailio-pods-before.json": tc.before, "kamailio-pods-after.json": tc.after} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, _, err := ReadM09P2(dir, "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae", "g0b", tc.variant)
		if err != nil {
			t.Fatal(err)
		}
		if got := obs[5]; got.Kind != "m09-incarnation" || string(got.Result) != tc.result || !strings.Contains(fmt.Sprint(got.Reasons), tc.want) {
			t.Errorf("%s: %s %s %q, want m09-incarnation %s with %q", tc.name, got.Kind, got.Result, got.Reasons, tc.result, tc.want)
		}
	}
}

// dropEnd leaves the 200 to ua-a's first re-INVITE out of the capture.
func dropEnd(r *Run) {
	drop(r, func(u capture.UDP) bool {
		return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) && bytes.Contains(u.Payload, []byte(": 2 INVITE"))
	})
}

// Only a restart between the end of the first re-INVITE and the second
// counts.
func TestRestarted(t *testing.T) {
	r, _ := m09P2Run(t, "restart")
	t0, _, _ := established(r.A.SIP)
	good := restart{"1-a", "2-b", t0.Add(5 * time.Second), t0.Add(7 * time.Second)}
	for _, tc := range []struct {
		name string
		edit func(r *Run, x *restart)
		want string
	}{
		{"in the call", func(*Run, *restart) {}, ""},
		{"the same incarnation", func(_ *Run, x *restart) { x.After = x.Before }, `was "1-a" before the restart and "1-a" after it`},
		{"no incarnation before", func(_ *Run, x *restart) { x.Before = "" }, `was "" before`},
		{"not seen open again", func(_ *Run, x *restart) { x.After, x.To = "", time.Time{} }, `and "" after it`},
		{"no time of its end", func(_ *Run, x *restart) { x.To = time.Time{} }, "incarnation was"},
		{"before the first re-INVITE ended", func(_ *Run, x *restart) { x.From = t0.Add(4 * time.Second) }, "no end of re-INVITE 2 before the restart"},
		{"still going on at the second re-INVITE", func(_ *Run, x *restart) { x.To = t0.Add(9 * time.Second) }, "no re-INVITE 3 after the restart"},
		{"no second re-INVITE", func(r *Run, _ *restart) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("3 INVITE")) })
		}, "no re-INVITE 3 after the restart"},
		{"the first re-INVITE's end not captured", func(r *Run, _ *restart) { dropEnd(r) }, "no end of re-INVITE 2 before the restart"},
		{"no topology", func(r *Run, _ *restart) { r.Unread = map[string]string{"topology.json": "missing or empty"} }, "topology.json: missing"},
	} {
		r, x := r, good
		tc.edit(&r, &x)
		want := "void"
		if tc.want == "" {
			want = "holds"
		}
		if got := r.restarted(x); string(got.Result) != want || !strings.Contains(fmt.Sprint(got.Reasons), tc.want) {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, got.Result, got.Reasons, want, tc.want)
		}
	}
}

func TestM09P2(t *testing.T) {
	t.Parallel()
	const good = "m09-sip holds, m09-ng holds, m09-media holds, m09-query holds, m09-block holds"
	request := func(suffix string) func(capture.UDP) bool {
		return func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(suffix+"e")) }
	}
	// addRestore puts an offer id after the accepted answer.
	addRestore := func(r *Run, answer, id string) {
		i := slices.IndexFunc(r.Bridge, request(answer))
		u := r.Bridge[i]
		// With a cookie of its own, or it is a resend.
		u.Payload = []byte("x" + strings.NewReplacer("6:answer", "5:offer", "id39:", "id42:", answer, id).Replace(string(u.Payload)))
		r.Bridge = slices.Insert(slices.Clone(r.Bridge), i+1, u)
	}
	// refuse adds ua-b's 488 to re-INVITE cseq to the capture and stops ua-a
	// 5 s later.
	refuse := func(r *Run, cseq string) {
		i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
			return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 100")) && bytes.Contains(u.Payload, []byte(": "+cseq+" INVITE"))
		})
		u := r.Bridge[i]
		u.Payload = bytes.Replace(u.Payload, []byte("100 Trying"), []byte("488 Not Acceptable Here"), 1)
		r.Bridge = slices.Insert(slices.Clone(r.Bridge), i+1, u)
		r.A.Stopped = u.At.Add(5 * time.Second)
	}
	// logUntil ends a UA's sip.log with ua-b's final response to re-INVITE 3.
	logUntil := func(u *UA, sent bool) {
		u.SIP = u.SIP[:1+slices.IndexFunc(u.SIP, func(l SIPLine) bool { return l.Sent == sent && l.Status == 488 })]
	}
	for _, tc := range []struct {
		name, variant string
		edit          func(r *Run, qs *[]Query)
		row           int
		want, why     string
	}{
		{"the change", "change", func(*Run, *[]Query) {}, 0, "holds", ""},
		{"the refusals", "refused", func(*Run, *[]Query) {}, 0, "holds", ""},
		{"the restart", "restart", func(*Run, *[]Query) {}, 0, "holds", ""},
		{"491 after the restart", "restart", func(r *Run, _ *[]Query) {
			r.B.SIP = slices.Clone(r.B.SIP)
			r.B.SIP[slices.Index(r.B.SIP, final(r.B.SIP, true, 3))].Status = 491
		}, 0, "fail", "ua-b answered re-INVITE 3 with 491, want 488"},
		{"no restore after the restart", "restart", func(r *Run, _ *[]Query) { drop(r, request("-3-c-v2-xo")) }, 1, "fail", "re-INVITE 3: no offer"},
		{"that, and ua-a stopped 5 s after the refusal", "restart", func(r *Run, _ *[]Query) {
			drop(r, request("-3-c-v2-xo"))
			refuse(r, "3")
		}, 1, "fail", "acceptance-limit/m09-ng: re-INVITE 3: no offer 6e78368c2bcc94d8394aa0000445096f-3-...-v2-xo"},
		{"ua-a stopped 5 s after a refusal of the change", "change", func(r *Run, _ *[]Query) { refuse(r, "2") }, 1, "void", ""},
		{"the legs not known", "refused", func(r *Run, _ *[]Query) {
			drop(r, func(u capture.UDP) bool {
				return u.Src == uaBSIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) && bytes.Contains(u.Payload, []byte("m=audio"))
			})
		}, 3, "void", "the capture lacks an SDP"},
		{"no audio for a second, a minute into the restart's call", "restart", func(r *Run, _ *[]Query) {
			from := r.B.In[0].At.Add(time.Minute)
			r.B.In = slices.DeleteFunc(slices.Clone(r.B.In), func(p Packet) bool { return p.At.After(from) && p.At.Before(from.Add(time.Second)) })
		}, 2, "fail", "no packet for 1"},
		{"the restart's call over after 30 s", "restart", func(r *Run, _ *[]Query) {
			r.A.SIP = slices.Clone(r.A.SIP)
			for i, l := range r.A.SIP {
				if l.Method == "BYE" {
					r.A.SIP[i].At = l.At.Add(m13Length - m09RestartLength)
				}
			}
		}, 0, "fail", "ua-a: the BYE at"},
		{"no query after the first change", "change", func(_ *Run, qs *[]Query) { *qs = (*qs)[1:] }, 3, "void", "end of re-INVITE 2"},
		{"the second re-INVITE not captured, no query before it", "change", func(r *Run, qs *[]Query) {
			drop(r, func(u capture.UDP) bool { return u.Src == uaASIP && bytes.Contains(u.Payload, []byte("3 INVITE")) })
			*qs = (*qs)[1:]
		}, 3, "void", "end of re-INVITE 2"},
		{"the end of the first re-INVITE not captured", "change", func(r *Run, _ *[]Query) { dropEnd(r) }, 3, "void", "end of re-INVITE 2"},
		{"no query after the last", "refused", func(_ *Run, qs *[]Query) { *qs = (*qs)[:3] }, 3, "void", "end of re-INVITE 5"},
		{"PCMU at the relay after a refusal", "refused", func(_ *Run, qs *[]Query) {
			(*qs)[1].Reply = bytes.ReplaceAll((*qs)[1].Reply, []byte("PCMA"), []byte("PCMU"))
		}, 3, "fail", "after re-INVITE 3 the relay has codec"},
		{"that, and no query after the last", "refused", func(_ *Run, qs *[]Query) {
			(*qs)[1].Reply = bytes.ReplaceAll((*qs)[1].Reply, []byte("PCMA"), []byte("PCMU"))
			*qs = (*qs)[:3]
		}, 3, "fail", "after re-INVITE 3 the relay has codec"},
		{"ua-b on PCMU after a refusal", "refused", func(r *Run, _ *[]Query) {
			r.B.Out = slices.Clone(r.B.Out)
			r.B.Out[len(r.B.Out)/2].PT = 0
		}, 2, "fail", "ua-b sent payload type 0"},
		{"no restore of the last", "refused", func(r *Run, _ *[]Query) { drop(r, request("-5-c-v2-xa")) }, 1, "fail", "re-INVITE 5: no answer"},
		{"the last restore refused by the relay", "refused", func(r *Run, _ *[]Query) {
			for _, js := range r.Journals {
				js[len(js)-1].Result = "error"
			}
		}, 1, "fail", `-5-c-v2-xa with "error", want ok`},
		{"a restore after the change", "change", func(r *Run, _ *[]Query) {
			addRestore(r, "-2-tb-a", "-2-c-v1-xo")
		}, 1, "fail", "re-INVITE 2: a restore, but ua-b accepts it"},
		{"a restore after the change back", "change", func(r *Run, _ *[]Query) {
			addRestore(r, "-3-tb-a", "-3-c-v2-xo")
		}, 1, "fail", "re-INVITE 3: a restore, but ua-b accepts it"},
		{"no answer of the change", "change", func(r *Run, _ *[]Query) { drop(r, request("-2-tb-a")) }, 1, "fail", "answer of re-INVITE 2"},
		{"no answer of the change back", "change", func(r *Run, _ *[]Query) { drop(r, request("-3-tb-a")) }, 1, "fail", "answer of re-INVITE 3"},
		{"the change's answer before its offer", "change", func(r *Run, _ *[]Query) {
			r.Bridge = slices.Clone(r.Bridge)
			i, j := slices.IndexFunc(r.Bridge, request("-2-c-ro")), slices.IndexFunc(r.Bridge, request("-2-tb-a"))
			r.Bridge[i].Payload, r.Bridge[j].Payload = r.Bridge[j].Payload, r.Bridge[i].Payload
		}, 1, "fail", "no offer and then an answer of re-INVITE 2"},
		{"the second re-INVITE offers PCMA", "refused", func(r *Run, _ *[]Query) {
			r.Bridge = slices.Clone(r.Bridge)
			i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.Src == uaASIP && bytes.Contains(u.Payload, []byte("3 INVITE")) })
			r.Bridge[i].Payload = bytes.Replace(r.Bridge[i].Payload, []byte("AVP 0"), []byte("AVP 8"), 1)
		}, 0, "void", "no re-INVITE 3 from ua-a that offers only payload type 0"},
		{"a reply without media after a refusal", "refused", func(_ *Run, qs *[]Query) { (*qs)[1].Reply = []byte("d6:result2:ok4:tagsdee") },
			3, "fail", "after re-INVITE 3 tag "},
		{"a broken reply after a refusal", "refused", func(_ *Run, qs *[]Query) { (*qs)[1].Reply = []byte("d6:result") }, 3, "fail", "the reply after re-INVITE 3: "},
		{"another port of the relay after a refusal", "refused", func(_ *Run, qs *[]Query) {
			(*qs)[1].Reply = bytes.ReplaceAll((*qs)[1].Reply, []byte("local porti2"), []byte("local porti3"))
		}, 3, "fail", "after re-INVITE 3 tag "},
		{"ua-a on PCMU after a refusal", "refused", func(r *Run, _ *[]Query) {
			r.A.Out = slices.Clone(r.A.Out)
			r.A.Out[len(r.A.Out)/2].PT = 0
		}, 2, "fail", "ua-a sent payload type 0"},
		{"ua-a's sip.log cut", "refused", func(r *Run, _ *[]Query) { logUntil(&r.A, false) }, 2, "void", "ua-a's sip.log does not show when re-INVITE 3 ended"},
		{"ua-b's sip.log cut", "refused", func(r *Run, _ *[]Query) { logUntil(&r.B, true) }, 2, "void", "ua-b's sip.log does not show when re-INVITE 3 ended"},
		{"the change refused", "change", func(r *Run, _ *[]Query) {
			r.A.SIP, r.B.SIP = slices.Clone(r.A.SIP), slices.Clone(r.B.SIP)
			for _, ls := range [][]SIPLine{r.A.SIP, r.B.SIP} {
				ls[slices.IndexFunc(ls, func(l SIPLine) bool { return l.Status == 200 && l.CSeq == 2 })].Status = 488
			}
		}, 0, "fail", "ua-b answered re-INVITE 2 with 488, want 200"},
	} {
		r, queries := m09P2Run(t, tc.variant)
		tc.edit(&r, &queries)
		obs, _ := M09P2(r, tc.variant, queries)
		if got := obs[tc.row]; string(got.Result) != tc.want || !strings.Contains(fmt.Sprint(got.Reasons), tc.why) || tc.want == "holds" && kinds(obs) != good {
			t.Errorf("%s: %s %q; %s, want %s with %q", tc.name, got.Kind, got.Reasons, kinds(obs), tc.want, tc.why)
			for _, o := range obs {
				t.Logf("%s %s %.600q", o.Kind, o.Result, o.Reasons)
			}
		}
	}
}

// Each UA sends the codec agreed on, from a second after a
// re-INVITE's final response to the next request.
func TestSentCodecs(t *testing.T) {
	a, b := m13Logs(t)
	at := func(lines []SIPLine, sent bool, cseq uint32) time.Time { return final(lines, sent, cseq).At }
	// packets sends PCMU every 20 ms of the call, and PCMA from from to to.
	packets := func(from, to time.Time) []Packet {
		var ps []Packet
		for i := range 1600 {
			p := Packet{At: a[3].At.Add(time.Duration(i) * 20 * time.Millisecond)}
			if !p.At.Before(from) && p.At.Before(to) {
				p.PT = 8
			}
			ps = append(ps, p)
		}
		return ps
	}
	change, back := at(a, false, 2), at(a, false, 3)
	lost := slices.Clone(a)
	lost[slices.Index(lost, final(lost, false, 2))+1].Missing = 1
	uaOf := func(name string, lines []SIPLine, out []Packet) UA { return UA{Name: name, SIP: lines, Out: out} }
	for _, c := range []struct {
		name        string
		ua          UA
		fail, lacks string
	}{
		{"the change and back", uaOf("ua-a", a, packets(change, back)), "", ""},
		{"ua-b, by the responses it sent", uaOf("ua-b", b, packets(at(b, true, 2), at(b, true, 3))), "", ""},
		{"PCMU for half a second more", uaOf("ua-a", a, packets(change.Add(500*time.Millisecond), back.Add(500*time.Millisecond))), "", ""},
		{"PCMU for a second and a half more", uaOf("ua-a", a, packets(change.Add(1500*time.Millisecond), back)), "ua-a sent payload type 0 at ", ""},
		{"no change", uaOf("ua-a", a, packets(back, back)), "ua-a sent payload type 0 at ", ""},
		{"no change back", uaOf("ua-a", a, packets(change, back.Add(time.Minute))), "ua-a sent payload type 8 at ", ""},
		{"no packet", uaOf("ua-a", a, nil), "", "ua-a's rtp-out.tsv has no packet after re-INVITE 2; ua-a's rtp-out.tsv has no packet after re-INVITE 3"},
		{"no change back and no BYE", uaOf("ua-a", a[:len(a)-2], packets(change, back.Add(time.Minute))), "", "ua-a's sip.log does not show when re-INVITE 3 ended and what came next"},
		{"no change and no BYE", uaOf("ua-a", a[:len(a)-2], packets(back, back)), "ua-a sent payload type 0 at ", "ua-a's sip.log does not show when re-INVITE 3 ended and what came next"},
		{"no sip.log", uaOf("ua-a", nil, packets(back, back)), "", "ua-a's sip.log does not show when re-INVITE 2 ended and what came next; ua-a's sip.log does not show when re-INVITE 3 ended and what came next"},
		{"a line lost right after the change", uaOf("ua-a", lost, packets(change, back)), "", "ua-a's rtp-out.tsv has no packet after re-INVITE 2"},
	} {
		fails, lacks := sentCodecs(c.ua, c.ua.Name == "ua-b", []uint32{2, 3}, []string{judge.PCMA, judge.PCMU})
		if got, lack := strings.Join(fails, "; "), strings.Join(lacks, "; "); (got == "") != (c.fail == "") || !strings.HasPrefix(got, c.fail) || lack != c.lacks {
			t.Errorf("%s: got %q and lacks %q, want %q and %q", c.name, got, lack, c.fail, c.lacks)
		}
	}
}
