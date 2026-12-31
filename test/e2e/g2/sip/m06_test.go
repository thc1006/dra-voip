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
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// endAt returns lines with their BYE at at.
func endAt(lines []SIPLine, at time.Time) []SIPLine {
	lines = slices.Clone(lines)
	for i, l := range lines {
		if l.Method == "BYE" {
			lines[i].At = at
		}
	}
	return lines
}

func TestM06Row(t *testing.T) {
	// The rows are what str_hash, built with cc, returns for size 256.
	for id, want := range map[string]uint32{"": 5, "a": 6, "m06-held": 2, "dra-voip-01@10.77.0.21": 161} {
		if got, ok := M06Row(id); got != want || !ok {
			t.Errorf("M06Row(%q) = %d, %t; want %d", id, got, ok, want)
		}
	}
	if _, ok := M06Row("m06-é"); ok {
		t.Error("M06Row took a Call-ID that is not ASCII")
	}
}

// m06Run returns a run of M06's variant hold that holds: m09Run's call,
// held at 200 s and resumed at 400 s, and the offer of a second call 302 s
// after t0. The relay replies to the call's first offer at t0.
func m06Run(t *testing.T) (M06HoldRun, call) {
	t.Helper()
	x, c := m09Run(t, 200*time.Second, 600)
	x.A.SIP = slices.DeleteFunc(x.A.SIP, func(l SIPLine) bool { return l.CSeq == 4 || l.CSeq == 5 })
	r := M06HoldRun{Run: x, Args: []string{"-DD", "-A", "HASH_TABLE_TOUT=300"}, Totals: [2]int{1, 0}}
	held, _ := M06Row(c.ID)
	for i := 0; ; i++ {
		r.Second = fmt.Sprint("m06-second-", i)
		if row, _ := M06Row(r.Second); row == held {
			break
		}
	}
	t0, _, _ := established(x.A.SIP)
	r.Run = byeAfter(r.Run, m06HeldLength)
	r.A.SIP, r.B.SIP = endAt(x.A.SIP, t0.Add(m06HeldLength)), endAt(x.B.SIP, t0.Add(m06HeldLength))
	// m01 was recorded days before ua-a's sip.log.
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	first, err := requests(x.Bridge, kamNG.Addr(), gate, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.edit(func(u *capture.UDP) { u.At = t0 }, first[0].Cookie, "6:result")
	r.add(secondOffer(r, t0.Add(302*time.Second), 0))
	return r, c
}

// secondOffer is the offer of r's second call to relay i's gate at at.
func secondOffer(r M06HoldRun, at time.Time, i int) capture.UDP {
	relay := r.Topology.Relays[i]
	u := ngDatagram(60, kamNG, netip.AddrPortFrom(relay.IP, relay.NGPort), "command", "offer", "call-id", r.Second)
	u.At = at
	return u
}

func TestM06Replaced(t *testing.T) {
	t.Parallel()
	r, c := m06Run(t)
	t0, _, _ := established(r.A.SIP)
	second := "7:call-id" + fmt.Sprint(len(r.Second)) + ":" + r.Second
	offerAt := func(d time.Duration) func(*M06HoldRun) {
		return func(r *M06HoldRun) { r.edit(func(u *capture.UDP) { u.At = t0.Add(d) }, second) }
	}
	for _, tc := range []struct {
		name string
		edit func(r *M06HoldRun)
		want string // a part of the reason
	}{
		{"as it should", func(*M06HoldRun) {}, ""},
		{"the second offer at the other relay", func(r *M06HoldRun) {
			r.edit(func(u *capture.UDP) { u.Dst = netip.AddrPortFrom(r.Topology.Relays[1].IP, r.Topology.Relays[1].NGPort) }, second)
		}, ""},
		{"g2.cfg's own hash_table_tout", func(r *M06HoldRun) { r.Args = r.Args[:1] }, "HASH_TABLE_TOUT=300"},
		{"a second call in another row", func(r *M06HoldRun) { r.Second += "x" }, "is not in the row"},
		{"the held entry not counted", func(r *M06HoldRun) { r.Totals[0] = 0 }, "0 entries before"},
		{"the held entry left", func(r *M06HoldRun) { r.Totals[1] = 1 }, "1 after its delete"},
		{"no count of the entries", func(r *M06HoldRun) { r.SceneUnread = []string{"totals: missing"} }, "totals: missing"},
		{"no second offer", func(r *M06HoldRun) { r.edit(func(u *capture.UDP) { u.Dst = kamNG }, second) }, "lacks the reply"},
		{"no reply to the first offer", func(r *M06HoldRun) { r.edit(func(u *capture.UDP) { u.Src = kamNG }, "6:result", "d3:sdp") }, "lacks the reply"},
		{"no resume captured", func(r *M06HoldRun) { r.edit(func(u *capture.UDP) { u.Dst = kamNG }, "INVITE sip:", "3 INVITE") }, "lacks the reply"},
		{"the second offer too soon", offerAt(300 * time.Second), "came 5m0s after"},
		{"the second offer after the resume", offerAt(401 * time.Second), "after the resume"},
	} {
		x := r
		x.Bridge = slices.Clone(r.Bridge)
		tc.edit(&x)
		if voids := strings.Join(x.replaced(c), "; "); !strings.Contains(voids, tc.want) || (voids == "") != (tc.want == "") {
			t.Errorf("%s: got %q, want %q", tc.name, voids, tc.want)
		}
	}
}

func TestM06Hold(t *testing.T) {
	t.Parallel()
	r, c := m06Run(t)
	t0, _, _ := established(r.A.SIP)
	other := netip.AddrPortFrom(r.Topology.Relays[1].IP, r.Topology.Relays[1].NGPort)
	if c.Relay.Name != r.Topology.Relays[0].Name {
		t.Fatalf("the call is on %s", c.Relay.Name)
	}
	both := func(r *M06HoldRun) {
		u := ngDatagram(61, kamNG, other, "command", "offer", "call-id", c.ID)
		u.At = t0.Add(400 * time.Second)
		r.add(u)
	}
	for _, tc := range []struct {
		name string
		edit func(r *M06HoldRun)
		want string
	}{
		{"as it should", func(*M06HoldRun) {}, "m06-resume holds, m06-media holds, m06-block holds"},
		{"the held entry left", func(r *M06HoldRun) { r.Totals[1] = 1 }, "m06-resume void, m06-media void, m06-block holds"},
		{"another re-INVITE", func(r *M06HoldRun) {
			r.A.SIP = slices.Insert(r.A.SIP, 9, SIPLine{At: t0.Add(500 * time.Second), Sent: true, Start: "INVITE", CSeq: 4, Method: "INVITE"})
		}, "m06-resume void, m06-media void, m06-block holds"},
		{"the resume refused", func(r *M06HoldRun) { r.A.SIP[8].Start, r.A.SIP[8].Status = "SIP/2.0 500 x", 500 },
			"m06-resume fail, m06-media void, m06-block holds"},
		{"ended after 500 s", func(r *M06HoldRun) { r.A.SIP = endAt(r.A.SIP, t0.Add(500*time.Second)) }, "m06-resume fail, m06-media void, m06-block holds"},
		{"the resume at the other relay", func(r *M06HoldRun) {
			r.edit(func(u *capture.UDP) { u.Dst = other }, requestPrefix(c.ID, 3))
		}, "m06-resume fail, m06-media void, m06-block holds"},
		{"the resume at both relays", both, "m06-resume fail, m06-media void, m06-block holds"},
		// A resume that went wrong fails whatever else is missing.
		{"the same, the held entry left", func(r *M06HoldRun) { both(r); r.Totals[1] = 1 }, "m06-resume fail, m06-media void, m06-block holds"},
		{"the same, a frame cut short", func(r *M06HoldRun) { both(r); r.BridgeStats.Truncated = 1 }, "m06-resume fail, m06-media void, m06-block holds"},
		{"a frame cut short", func(r *M06HoldRun) { r.BridgeStats.Truncated = 1 }, "m06-resume void, m06-media void, m06-block holds"},
		{"an unreadable request at the other relay", func(r *M06HoldRun) {
			r.add(capture.UDP{At: t0.Add(400 * time.Second), Src: kamNG, Dst: other, Payload: []byte("x")})
		}, "m06-resume void, m06-media void, m06-block holds"},
		{"ua-b silent for the last 10 s", func(r *M06HoldRun) { silent(&r.Run, c, t0.Add(590*time.Second)) }, "m06-resume holds, m06-media fail, m06-block holds"},
		{"no answer for the resume, stopped at 500 s", func(r *M06HoldRun) {
			r.dropNG("answer")
			r.Run = stops(r.Run, c.ID, "ua-b", "BYE sip:ua@10.77.0.21 SIP/2.0", 500*time.Second)
			r.B.Stopped, r.B.Exit = r.A.SIP[3].At.Add(500*time.Second), "1"
		}, "m06-resume fail, m06-media void, m06-block holds"},
		{"no RelayEpoch at the end", func(r *M06HoldRun) { r.Epochs = nil }, "m06-resume holds, m06-media void, m06-block fail"},
	} {
		x := r
		x.A.SIP, x.Bridge = slices.Clone(r.A.SIP), slices.Clone(r.Bridge)
		// To judge the tones in each row takes minutes with -race.
		if tc.name != "as it should" {
			x.Unread = map[string]string{"ua-a/out/recv.wav": "not judged", "ua-b/out/recv.wav": "not judged"}
		}
		tc.edit(&x)
		if obs, _ := M06Hold(x); kinds(obs) != tc.want {
			t.Errorf("%s: got %s, want %s: %v", tc.name, kinds(obs), tc.want, obs)
		}
	}
	kam, a := r.kamailio("ua-a")
	_, b := r.kamailio("ua-b")
	for i, late := range []time.Duration{3 * time.Millisecond, 250 * time.Millisecond} {
		re, _ := firstSIP(r.Bridge, a, kam, c.ID, func(m sipmsg.Message) bool { return requestOf("INVITE")(m) && m.CSeqNum == m09Moved[i] })
		u := sipDatagram(0, kam, b, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", fmt.Sprint(m09Moved[i], " INVITE"), "")
		u.At, u.Payload = re.At.Add(late), bytes.Replace(u.Payload, []byte("m13"), []byte(c.ID), 1)
		r.add(u)
	}
	want := []string{"the hold went on to ua-b 3ms after ua-a sent it", "the resume went on to ua-b 250ms after ua-a sent it"}
	if _, notes := M06Hold(r); len(notes) < 2 || !slices.Equal(notes[len(notes)-2:], want) {
		t.Errorf("notes %q, want %q last", notes, want)
	}
}

// silent makes c's callee stop at at: it sends nothing more and ua-a hears
// nothing more.
func silent(r *Run, c call, at time.Time) {
	late := func(p Packet) bool { return p.At.After(at) }
	r.B.Out, r.A.In = slices.DeleteFunc(slices.Clone(r.B.Out), late), slices.DeleteFunc(slices.Clone(r.A.In), late)
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool {
		return u.At.After(at) && (u.Src == c.Legs.Callee.RTP || u.Dst == c.Legs.Caller.RTP)
	})
	r.BridgeStats.Frames = len(r.Bridge)
	r.BridgeStderr = tcpdumpStderr(len(r.Bridge), len(r.Bridge), 0)
}

func TestM06Long(t *testing.T) {
	t.Parallel()
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = ng13Logs(t)
	r.Epochs = []v1alpha1.RelayEpoch{{}}
	r.Clock = time.Millisecond
	t0, _, _ := established(r.A.SIP)
	// To judge the tones of the whole call takes minutes with -race.
	const short = 40 * time.Second
	// The sequence numbers wrap after 1,311 s. A call of m06Length takes
	// up to 2.9 GiB with -race.
	const wrapped = 1400 * time.Second
	untoned := func(r *Run) {
		r.Unread = map[string]string{"ua-a/out/recv.wav": "not judged", "ua-b/out/recv.wav": "not judged"}
	}
	runs := map[time.Duration]Run{}
	for _, length := range []time.Duration{short, wrapped} {
		x := r
		x.A.SIP, x.B.SIP = endAt(r.A.SIP, t0.Add(length)), endAt(r.B.SIP, t0.Add(length))
		if length == short {
			scripted(&x, t0, int(length/time.Second))
		} else {
			talked(&x, t0, int(length/time.Second))
		}
		bridged(&x, c.Legs)
		runs[length] = x
	}
	for _, tc := range []struct {
		name   string
		length time.Duration
		edit   func(r *Run)
		want   string
	}{
		{"as it should", short, func(*Run) {}, "m06-media holds, m06-block holds"},
		{"ended a second early", short, func(r *Run) { r.A.SIP = endAt(r.A.SIP, t0.Add(short-time.Second)) }, "m06-media fail, m06-block holds"},
		{"refused", short, func(r *Run) { r.A.SIP[3].Start, r.A.SIP[3].Status = "SIP/2.0 503 x", 503 }, "m06-media fail, m06-block holds"},
		{"no logs of the UAs", short, func(r *Run) { r.A.SIP, r.B.SIP, r.Bridge = nil, nil, nil }, "m06-media void, m06-block void"},
		{"past the wrap", wrapped, untoned, "m06-media void, m06-block holds"},
		{"ua-b silent for the last 10 s", wrapped, func(r *Run) { untoned(r); silent(r, c, t0.Add(wrapped-10*time.Second)) },
			"m06-media fail, m06-block holds"},
	} {
		x := runs[tc.length]
		x.A.SIP = slices.Clone(x.A.SIP)
		tc.edit(&x)
		obs, _ := x.m06Up(tc.length)
		if tc.name == "past the wrap" && len(obs[0].Reasons) != 2 {
			t.Errorf("%s: got %q, want the two recordings alone", tc.name, obs[0].Reasons)
		}
		if kinds(obs) != tc.want {
			t.Errorf("%s: got %s, want %s: %q", tc.name, kinds(obs), tc.want, obs)
		}
	}
	// M06Long wants a call of 3,700 s, which the SIP alone shows.
	for end, early := range map[time.Duration]bool{3700 * time.Second: false, 3699 * time.Second: true} {
		x := runs[short]
		x.A.SIP = endAt(r.A.SIP, t0.Add(end))
		if obs, _ := M06Long(x); strings.Contains(fmt.Sprint(obs), "ua-a: the BYE at") != early {
			t.Errorf("ended after %v: got %q, want its BYE early: %v", end, obs, early)
		}
	}
}
