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
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// stops returns r as it is if UA by, stopped d after ua-a's 200, sends the
// request start 1 ms later and the call ends with it.
func stops(r Run, callID, by, start string, d time.Duration) Run {
	at := r.A.SIP[3].At.Add(d)
	late := func(p Packet) bool { return p.At.After(at) }
	method, _, _ := strings.Cut(start, " ")
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool { return u.At.After(at) })
	for _, u := range []*UA{&r.A, &r.B} {
		u.Out, u.In = slices.DeleteFunc(slices.Clone(u.Out), late), slices.DeleteFunc(slices.Clone(u.In), late)
		u.SIP = slices.DeleteFunc(slices.Clone(u.SIP), func(l SIPLine) bool { return l.At.After(at) })
		sent := u.Name == by
		l := SIPLine{At: at.Add(time.Millisecond), Sent: sent, Start: start, CSeq: 9, Method: method}
		src, dst := kamSIP, uaASIP
		if u.Name == "ua-b" {
			dst = uaBSIP
		}
		if sent {
			src, dst = dst, src
		} else {
			l.At = l.At.Add(time.Millisecond)
		}
		u.SIP = append(u.SIP, l)
		m := sipua.Msg{Start: start, Hdrs: [][2]string{{"call-id", callID}, {"cseq", "9 " + method}}}
		r.Bridge = append(r.Bridge, capture.UDP{At: l.At, Src: src, Dst: dst, Payload: m.Bytes()})
	}
	return r
}

// lacking returns r without the file name.
func lacking(r Run, name string) Run {
	r.Unread = maps.Clone(r.Unread)
	if r.Unread == nil {
		r.Unread = map[string]string{}
	}
	r.Unread[name] = "missing or empty"
	return r
}

func TestUntil(t *testing.T) {
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	for end, want := range map[int]window{10: {at(5), at(9)}, 30: {at(5), at(20)}, 6: {}, 1: {}} {
		if got := (window{at(5), at(20)}).until(at(end)); got != want {
			t.Errorf("until(%d) = %v, want %v", end, got, want)
		}
	}
}

// TestStopped: a stop by the driver voids what it caused and what the run
// then lacks, and hides no failure from before it.
func TestStopped(t *testing.T) {
	t.Parallel()
	const bye, cancel = "BYE sip:ua@10.77.0.21 SIP/2.0", "CANCEL sip:ua-b@10.77.0.22 SIP/2.0"
	good, c := ng13Run(t)
	good = byeAfter(answeredAt(good, good.A.SIP[3].At), ng13Length)
	t0 := good.A.SIP[3].At
	// Some of the capture's media is m01's, of a week before.
	drop(&good, func(u capture.UDP) bool {
		_, _, err := rtp.Parse(u.Payload)
		return err == nil && u.At.Before(t0.Add(-time.Hour))
	})
	// died has ua-a killed at 25 s, and ua-b, which goes on, stopped at 180 s.
	died := good
	end := t0.Add(25 * time.Second)
	before := func(ps []Packet) []Packet {
		return slices.DeleteFunc(slices.Clone(ps), func(p Packet) bool { return p.At.After(end) })
	}
	died.A.Out, died.A.In, died.B.In = before(good.A.Out), before(good.A.In), before(good.B.In)
	died.A.SIP = slices.DeleteFunc(slices.Clone(good.A.SIP), func(l SIPLine) bool { return l.At.After(end) })
	died.B.SIP = byeLost(good, "ua-b").B.SIP
	died.Bridge = slices.DeleteFunc(slices.Clone(good.Bridge), func(u capture.UDP) bool {
		m, err := sipua.Parse(u.Payload)
		return err == nil && strings.HasSuffix(m.Get("cseq"), " BYE") || u.At.After(end) && (u.Src == c.Legs.Caller.RTP || u.Dst == c.Legs.Callee.RTP)
	})
	died = stops(died, c.ID, "ua-b", bye, 180*time.Second)
	died.A.SIP, died.A.Exit = died.A.SIP[:len(died.A.SIP)-1], "137"
	diedNoLog := lacking(died, "ua-b/out/sip.log")
	diedNoLog.B.SIP = nil
	// rings has no answer, and ua-a stopped 4 s after its INVITE.
	rings := good
	rings.Bridge = slices.DeleteFunc(slices.Clone(good.Bridge), func(u capture.UDP) bool {
		return u.Src != uaASIP || !bytes.HasPrefix(u.Payload, []byte("INVITE ")) || !u.At.Before(t0)
	})
	rings = stops(rings, c.ID, "ua-a", cancel, 4*time.Second)
	last := len(rings.A.SIP) - 1
	rings.A.SIP, rings.B.SIP = []SIPLine{rings.A.SIP[0], rings.A.SIP[1], rings.A.SIP[last]}, nil
	rings.A.In, rings.A.Out, rings.B.In, rings.B.Out, rings.A.Exit = nil, nil, nil, nil, "1"
	ringsNoLog := lacking(rings, "ua-a/out/sip.log")
	ringsNoLog.A.SIP = nil
	cut := stops(good, c.ID, "ua-a", bye, 15*time.Second)
	cut.A.Exit = "1"
	b := stops(good, c.ID, "ua-b", bye, 15*time.Second)
	// A 500 to re-INVITE 2, which came before the stop.
	wrong := cut
	wrong.A.SIP = slices.Clone(cut.A.SIP)
	i := slices.IndexFunc(wrong.A.SIP, func(l SIPLine) bool { return l.Status == 488 })
	wrong.A.SIP[i].Start, wrong.A.SIP[i].Status = "SIP/2.0 500 Server Internal Error", 500
	// The proxy keeps ua-a's BYE, so ua-b goes on until its stop.
	kept := byeKept(good)
	kept = stops(kept, c.ID, "ua-b", bye, 180*time.Second)
	// The proxy keeps ua-a's INVITE, which ends after Timer B; ua-b sends
	// nothing when stopped.
	unanswered := rings
	unanswered.A.SIP, unanswered.Bridge = rings.A.SIP[:2], without(rings, "CANCEL ").Bridge
	unanswered.A.Exit, unanswered.B.Exit = "1", "0"
	// keptCut is cut with ua-a's BYE kept too, and a capture until 17 s.
	keptCut := cut
	drop(&keptCut, func(u capture.UDP) bool { return u.Dst == uaBSIP && bytes.HasPrefix(u.Payload, []byte("BYE ")) })
	keptCut.B.SIP = byeLost(cut, "ua-b").B.SIP
	keptCut.Bridge = append(keptCut.Bridge, capture.UDP{At: t0.Add(17 * time.Second), Src: c.Legs.Callee.RTP, Dst: c.Legs.RelayForCallee.RTP})
	crossed := keptCut
	crossed.Bridge = append(slices.Clone(keptCut.Bridge), sipDatagram(0, uaBSIP, kamSIP, bye, "1 BYE", ""))
	last = len(crossed.Bridge) - 1
	crossed.Bridge[last].At = t0.Add(15 * time.Second)
	crossed.Bridge[last].Payload = bytes.Replace(crossed.Bridge[last].Payload, []byte("m13"), []byte(c.ID), 1)
	apart := cut
	apart.Clock = 20 * time.Millisecond
	apart.B.SIP = slices.Clone(cut.B.SIP)
	apart.B.SIP[len(apart.B.SIP)-1].At = t0.Add(15*time.Second - 15*time.Millisecond)
	// No relay takes the offer of a call that ua-b answers.
	bare := cut
	bare.Bridge = slices.DeleteFunc(slices.Clone(cut.Bridge), func(u capture.UDP) bool { return u.Src == relayNG })
	bareLossy := bare
	bareLossy.BridgeStats.FragmentsDropped = 1
	noClock := func(r Run) Run {
		r.Clock = anyClock
		return lacking(r, "clock/probe-ua-2.txt")
	}
	unclocked := noClock(cut)
	// dead has the relay send ua-b nothing from 5 s on.
	dead := func(r Run) Run {
		r.B.In = slices.DeleteFunc(slices.Clone(r.B.In), func(p Packet) bool { return p.At.After(t0.Add(5 * time.Second)) })
		drop(&r, func(u capture.UDP) bool { return u.Dst == c.Legs.Callee.RTP && u.At.After(t0.Add(5*time.Second)) })
		return r
	}
	silent := dead(cut)
	noIn := silent
	noIn.B.In = nil
	// gap has ua-b get nothing between 5 and 7 s.
	gap := cut
	gap.B.In = slices.DeleteFunc(slices.Clone(cut.B.In), func(p Packet) bool {
		return p.At.After(t0.Add(5*time.Second)) && p.At.Before(t0.Add(7*time.Second))
	})
	// late has ua-b log what came between 5 and 6 s at 6 s.
	late := cut
	late.B.In = slices.Clone(cut.B.In)
	for i, p := range late.B.In {
		if p.At.After(t0.Add(5*time.Second)) && p.At.Before(t0.Add(6*time.Second)) {
			late.B.In[i].At = t0.Add(6 * time.Second)
		}
	}
	// ringing has ua-b answer 2 s after the INVITE.
	ringing := func(r Run) Run {
		r.Bridge = slices.Clone(r.Bridge)
		for i, u := range r.Bridge {
			if u.Src == uaASIP && bytes.HasPrefix(u.Payload, []byte("INVITE ")) && u.At.Before(t0) {
				r.Bridge[i].At = t0.Add(-2 * time.Second)
			}
		}
		return r
	}
	slow := ringing(stops(good, c.ID, "ua-a", bye, 28500*time.Millisecond))
	slow.A.Exit = "1"
	early := ringing(byeAfter(good, 27*time.Second))
	early = lacking(lacking(early, "ua-a/out/sip.log"), "ua-b/out/sip.log")
	early.A.SIP, early.B.SIP = nil, nil
	for _, tc := range []struct {
		name          string
		run           Run
		ua            string
		after         time.Duration
		want, without string
	}{
		{"ua-a died at 25 s, ua-b stopped at 180 s", died, "ua-b", 180 * time.Second, "void void fail holds", "fail void fail holds"},
		{"the same, no sip.log of ua-b", diedNoLog, "ua-b", 180 * time.Second, "void void fail holds", "fail void fail holds"},
		{"no answer, ua-a stopped after 4 s", rings, "ua-a", 4 * time.Second, "void void void void", "fail void void fail"},
		{"the same, no sip.log of ua-a", ringsNoLog, "ua-a", 4 * time.Second, "void void void void", "fail void void fail"},
		{"ua-a stopped after 15 s", cut, "ua-a", 15 * time.Second, "void void void holds", "fail holds fail holds"},
		{"ua-b stopped after 15 s", b, "ua-b", 15 * time.Second, "void void void holds", "fail void fail holds"},
		{"a 500 to re-INVITE 2, ua-a stopped after 15 s", wrong, "ua-a", 15 * time.Second, "fail void void holds", "fail holds fail holds"},
		{"a BYE after 15 s, ua-a stopped after 16 s", cut, "ua-a", 16 * time.Second, "fail holds void holds", "fail holds fail holds"},
		{"no BYE to ua-b, which was stopped at 180 s", kept, "ua-b", 180 * time.Second, "fail holds holds holds", "fail holds holds holds"},
		{"ua-a stopped after 15 s, no BYE to ua-b", keptCut, "ua-a", 15 * time.Second, "fail void void holds", "fail holds fail holds"},
		{"the same, which had sent one", crossed, "ua-a", 15 * time.Second, "void void void holds", "fail holds fail holds"},
		{"no INVITE to ua-b, which was stopped at 180 s", unanswered, "ua-b", 180 * time.Second, "void void void fail", "void void void fail"},
		{"ua-a stopped after 15 s, ua-b's clock 15 ms behind", apart, "ua-a", 15 * time.Second, "void void void holds", "fail holds fail holds"},
		{"ua-a stopped after 15 s, clocks without a bound", unclocked, "ua-a", 15 * time.Second, "void void void holds", "fail holds fail holds"},
		{"a BYE after 15 s, ua-a stopped after 16 s, no capture", unread(cut), "ua-a", 16 * time.Second, "fail void void void", "fail void fail void"},
		{"a BYE after 15 s, ua-a stopped after 16 s, clocks without a bound", unclocked, "ua-a", 16 * time.Second, "fail holds void holds", "fail holds fail holds"},
		{"ua-a died at 25 s, ua-b stopped at 180 s, clocks without a bound", noClock(died), "ua-b", 180 * time.Second, "void void fail holds", "fail void fail holds"},
		{"no answer, ua-a stopped after 4 s, clocks without a bound", noClock(rings), "ua-a", 4 * time.Second, "void void void void", "fail void void fail"},
		{"a BYE after 15 s, ua-b stopped at 180 s, clocks without a bound, no capture", noClock(unread(cut)), "ua-b", 180 * time.Second, "fail void void void", "fail void fail void"},
		{"no relay took the offer, ua-a stopped after 15 s", bare, "ua-a", 15 * time.Second, "void void void fail", "fail holds fail fail"},
		{"the same, a fragment lost", bareLossy, "ua-a", 15 * time.Second, "void void void void", "fail void fail void"},
		{"no media to ua-b after 5 s, ua-a stopped after 15 s", silent, "ua-a", 15 * time.Second, "void void fail holds", "fail holds fail holds"},
		{"the same, clocks without a bound", noClock(silent), "ua-a", 15 * time.Second, "void void fail holds", "fail holds fail holds"},
		{"the same, no capture", noClock(unread(silent)), "ua-a", 15 * time.Second, "void void void void", "fail void fail void"},
		{"the same, no rtp-in.tsv of ua-b", lacking(noIn, "ua-b/out/rtp-in.tsv"), "ua-a", 15 * time.Second, "void void fail holds", "fail holds fail holds"},
		{"no media to ua-b from 5 to 7 s, ua-a stopped after 15 s, clocks without a bound, no capture", noClock(unread(gap)), "ua-a", 15 * time.Second, "void void fail void", "fail void fail void"},
		{"ua-b's log a second late, ua-a stopped after 15 s", late, "ua-a", 15 * time.Second, "void void void holds", "fail holds fail holds"},
		{"ua-a stopped after 10 ms", stops(good, c.ID, "ua-a", bye, 10*time.Millisecond), "ua-a", 10 * time.Millisecond, "void void void holds", "fail holds fail holds"},
		{"ua-b stopped after 15 s, no capture", unread(b), "ua-b", 15 * time.Second, "void void void void", "fail void fail void"},
		{"ua-a stopped 28.5 s after a 200 that took 2 s", slow, "ua-a", 28500 * time.Millisecond, "void void void holds", "fail holds fail holds"},
		{"a BYE after 27 s, which only the capture has, ua-a stopped after 27.1 s", early, "ua-a", 27100 * time.Millisecond, "fail holds void holds", "fail holds holds holds"},
		{"a good call, ua-b stopped at 180 s", good, "ua-b", 180 * time.Second, "void holds holds holds", "holds holds holds holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// ng13-sip, ng13-ng, ng13-media and ng13-block.
			obs, _ := NG13(tc.run)
			if got := resultsOf(obs); got != tc.without {
				t.Errorf("without the record: NG13 %s, want %s: %q", got, tc.without, obs)
			}
			if tc.ua == "ua-a" {
				tc.run.A.Stopped = t0.Add(tc.after)
			} else {
				tc.run.B.Stopped = t0.Add(tc.after)
			}
			obs, _ = NG13(tc.run)
			if got := resultsOf(obs); got != tc.want {
				t.Errorf("NG13 %s, want %s: %q", got, tc.want, obs)
			}
			if why := "the driver stopped " + tc.ua; !strings.Contains(fmt.Sprint(obs[0].Reasons), why) {
				t.Errorf("ng13-sip %q, want %q in it", obs[0].Reasons, why)
			}
		})
	}
	// hung has ua-a stopped at 25 s without a BYE, and ua-b at 180 s.
	hung := died
	hung.A.Stopped, hung.B.Stopped = end, t0.Add(180*time.Second)
	hungLost := hung
	hungLost.A.Stopped = time.Time{}
	hungGap := hungLost
	hungGap.B.In = slices.DeleteFunc(slices.Clone(hungLost.B.In), func(p Packet) bool {
		return p.At.After(t0.Add(5*time.Second)) && p.At.Before(t0.Add(7*time.Second))
	})
	hungShort := hungLost
	hungShort.A.Out = slices.DeleteFunc(slices.Clone(hungLost.A.Out), func(p Packet) bool { return p.At.After(end.Add(-3 * time.Second)) })
	hungMute, hungNoOut := hungLost, hungLost
	hungMute.B.In = slices.DeleteFunc(slices.Clone(hungLost.B.In), func(p Packet) bool { return p.At.Before(t0.Add(4 * time.Second)) })
	hungNoOut.A.Out = nil
	brief := stops(good, c.ID, "ua-a", bye, time.Second)
	brief.A.SIP, brief.B.SIP, brief.A.Exit = brief.A.SIP[:len(brief.A.SIP)-1], brief.B.SIP[:len(brief.B.SIP)-1], "137"
	brief.Bridge = brief.Bridge[:len(brief.Bridge)-2]
	// diedB has ua-b killed at 25 s, and ua-a, which goes on to its BYE.
	diedB := good
	diedB.B.Out, diedB.B.In, diedB.A.In = before(good.B.Out), before(good.B.In), before(good.A.In)
	diedB.B.SIP, diedB.B.Exit = slices.DeleteFunc(slices.Clone(good.B.SIP), func(l SIPLine) bool { return l.At.After(end) }), "137"
	drop(&diedB, func(u capture.UDP) bool {
		return u.At.After(end) && (u.Src == c.Legs.Callee.RTP || u.Dst == c.Legs.Caller.RTP)
	})
	wrongOnly := good
	wrongOnly.A.SIP = slices.Clone(good.A.SIP)
	wrongOnly.A.SIP[i].Start, wrongOnly.A.SIP[i].Status = "SIP/2.0 500 Server Internal Error", 500
	// The time of the stop could not be read.
	for _, tc := range []struct {
		name string
		run  Run
		ua   string
		want string
	}{
		{"ua-a, a BYE after 15 s", cut, "ua-a", "void void void holds"},
		{"ua-b, a BYE after 15 s", b, "ua-b", "void void void holds"},
		{"ua-a, a CANCEL", rings, "ua-a", "void void void void"},
		{"ua-a, no sip.log and a CANCEL", ringsNoLog, "ua-a", "void void void void"},
		{"ua-a, a 500 to re-INVITE 2", wrong, "ua-a", "fail void void holds"},
		{"ua-b, a BYE of ua-a after 15 s", cut, "ua-b", "fail holds void holds"},
		{"ua-b, a BYE after 180 s", died, "ua-b", "void void fail holds"},
		{"ua-a, which sent no BYE, with ua-b stopped at 180 s", hungLost, "ua-a", "void void void holds"},
		{"ua-a, the same, clocks without a bound", noClock(hungLost), "ua-a", "void void void holds"},
		{"ua-a, the same, no media to ua-b from 5 to 7 s", hungGap, "ua-a", "void void fail holds"},
		{"ua-a, which sent no BYE, its rtp-out.tsv 3 s short", hungShort, "ua-a", "void void void holds"},
		{"ua-a, which sent no BYE, no media to ua-b after 5 s", dead(hungLost), "ua-a", "void void fail holds"},
		{"ua-a, which sent no BYE, no media to ua-b before 4 s, no recv.wav", lacking(hungMute, "ua-b/out/recv.wav"), "ua-a", "void void fail holds"},
		{"ua-a, which sent no BYE, no rtp-out.tsv", lacking(hungNoOut, "ua-a/out/rtp-out.tsv"), "ua-a", "void void void holds"},
		{"ua-a, which sent no BYE, media of 1 s", brief, "ua-a", "void void void holds"},
		{"ua-a, which sent no BYE, media of 1 s, no capture", unread(brief), "ua-a", "void void void void"},
		{"ua-b, which died at 25 s", diedB, "ua-b", "void holds void holds"},
		{"ua-b, which sent no BYE, no media to ua-b after 5 s", dead(good), "ua-b", "void holds fail holds"},
		{"ua-b, which sent no BYE, a 500 to re-INVITE 2", wrongOnly, "ua-b", "fail holds void holds"},
		{"ua-a, no capture", unread(cut), "ua-a", "void void void void"},
	} {
		t.Run("an unknown stop of "+tc.name, func(t *testing.T) {
			t.Parallel()
			obs, _ := NG13(lacking(tc.run, tc.ua+"/stopped"))
			if got := resultsOf(obs); got != tc.want || !strings.Contains(fmt.Sprint(obs[0].Reasons), tc.ua+"/stopped: missing or empty") {
				t.Errorf("NG13 %s, want %s and the file named: %q", got, tc.want, obs)
			}
		})
	}
	// The capture lacks what M13 wants of a re-INVITE. refused has ua-b refuse
	// re-INVITE 2.
	refused := cut
	no := sipua.Msg{Start: "SIP/2.0 488 Not Acceptable Here", Hdrs: [][2]string{{"call-id", c.ID}, {"cseq", "2 INVITE"}}}
	refused.Bridge = append(slices.Clone(cut.Bridge), capture.UDP{At: t0.Add(10 * time.Second), Src: uaBSIP, Dst: kamSIP, Payload: no.Bytes()})
	lossy, garbled := refused, refused
	lossy.BridgeStats.FragmentsDropped = 1
	garbled.Bridge = append(slices.Clone(refused.Bridge), capture.UDP{At: t0, Src: kamNG, Dst: relayNG, Payload: []byte("c9 d7:command")})
	for _, tc := range []struct {
		name string
		run  Run
		want string
	}{
		{"no refusal", cut, "void"},
		{"a refusal", refused, "fail"},
		{"a refusal, a fragment lost", lossy, "void"},
		{"a refusal, a garbled NG datagram", garbled, "void"},
	} {
		tc.run.A.Stopped = t0.Add(15 * time.Second)
		obs, _ := M13(tc.run, nil)
		has := map[string]bool{}
		for _, why := range obs[1].Reasons {
			for _, lack := range []string{"re-INVITE 2: no offer", "no re-INVITE 2 to"} {
				if strings.Contains(string(why), lack) {
					has[strings.Split(string(why), "-")[0]+" "+lack] = true
				}
			}
		}
		kind := map[string]string{"fail": "acceptance", "void": "observation"}[tc.want]
		if string(obs[1].Result) != tc.want || !has[kind+" re-INVITE 2: no offer"] || !has[kind+" no re-INVITE 2 to"] || len(has) != 2 {
			t.Errorf("%s of re-INVITE 2, ua-a stopped after 15 s: m13-ng %s %q, want %s for what re-INVITE 2 lacks", tc.name, obs[1].Result, obs[1].Reasons, tc.want)
		}
	}
	// So does a capture without a BYE that goes on after the refusal.
	noBYE := without(refused, "BYE ")
	for _, tc := range []struct {
		end  time.Duration
		want string
	}{{11500 * time.Millisecond, "acceptance-limit"}, {10500 * time.Millisecond, "observation-requirement"}} {
		run := noBYE
		drop(&run, func(u capture.UDP) bool { return u.At.After(t0.Add(tc.end)) })
		obs, _ := M13(run, nil)
		if why := tc.want + "/m13-ng: re-INVITE 2: no offer " + requestPrefix(c.ID, 2) + "...-v1-xo"; !strings.Contains(fmt.Sprint(obs[1].Reasons), why) {
			t.Errorf("a refusal at 10 s and a capture without a BYE until %v: m13-ng %q, want %q", tc.end, obs[1].Reasons, why)
		}
	}
	// held has the relay answer the restore, and no refusal of Kamailio to ua-a.
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	ask, reply := ngDatagram(9001, kamNG, gate, "command", "answer", "call-id", c.ID, "dra-request-id", requestPrefix(c.ID, 2)+"v1-xa"), ngDatagram(9001, gate, kamNG, "result", "ok")
	ask.At, reply.At = t0.Add(10010*time.Millisecond), t0.Add(10011*time.Millisecond)
	held := refused
	drop(&held, func(u capture.UDP) bool {
		return u.Src == kamSIP && u.Dst == uaASIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 488"))
	})
	held.Bridge = append(held.Bridge, ask, reply)
	for _, tc := range []struct {
		name string
		more []capture.UDP
		end  time.Duration
		want bool
	}{
		{"kept", nil, 15 * time.Second, true},
		{"kept, a capture until 10.5 s", nil, 10500 * time.Millisecond, false},
		{"sent on", []capture.UDP{{At: t0.Add(10012 * time.Millisecond), Src: kamSIP, Dst: uaASIP, Payload: no.Bytes()}}, 15 * time.Second, false},
	} {
		run := held
		run.Bridge = append(slices.Clone(held.Bridge), tc.more...)
		drop(&run, func(u capture.UDP) bool { return u.At.After(t0.Add(tc.end)) })
		run.A.Stopped = t0.Add(12 * time.Second)
		obs, _ := M13(run, nil)
		if got := strings.Contains(fmt.Sprint(obs[0].Reasons), "acceptance-limit/m13-sip: Kamailio got ua-b's 488 to re-INVITE 2 and sent ua-a none"); got != tc.want {
			t.Errorf("a 488 %s, ua-a stopped after 12 s: m13-sip %q, want it to fail for that: %t", tc.name, obs[0].Reasons, tc.want)
		}
	}
	// The first stop counts, and M13 is judged the same way.
	cut.A.Stopped, cut.B.Stopped = t0.Add(15*time.Second), t0.Add(16*time.Second)
	b.A.Stopped, b.B.Stopped = cut.B.Stopped, cut.A.Stopped
	for _, r := range []Run{cut, b, noClock(b), hung, noClock(hung)} {
		n, _ := NG13(r)
		m, _ := M13(r, nil)
		if got := resultsOf(n); got != "void void void holds" || strings.Contains(fmt.Sprint(m[0].Reasons), "BYE at") || strings.Contains(fmt.Sprint(m[0].Reasons), "came first") {
			t.Errorf("both stopped, the first before the end: NG13 %s, m13-sip %q; want void void void holds and no BYE", got, m[0].Reasons)
		}
	}
	// A stop within a second of ua-a's BYE may have cut the delete off.
	done := good
	drop(&done, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("7:command6:delete")) })
	for after, want := range map[time.Duration]string{10 * time.Millisecond: "observation-requirement", 2 * time.Second: "acceptance-limit"} {
		done.A.Stopped = t0.Add(ng13Length + after)
		m, _ := M13(done, nil)
		if want += "/m13-ng: no delete of the call after the BYE"; !strings.Contains(fmt.Sprint(m[1].Reasons), want) {
			t.Errorf("ua-a stopped %v after its BYE: m13-ng %q, want %q", after, m[1].Reasons, want)
		}
	}
	// A delete before the stop came too early.
	del := ngDatagram(0, kamNG, relayNG, "command", "delete", "call-id", c.ID, "from-tag", "fa")
	del.At = t0.Add(12 * time.Second)
	cut.Bridge = append(cut.Bridge, del)
	if m, _ := M13(cut, nil); m[1].Result != "fail" {
		t.Errorf("a delete 3 s before the stop: m13-ng %s, want fail: %q", m[1].Result, m[1].Reasons)
	}
}

// TestM13Due stops a UA after ua-b's refusal of re-INVITE 2 at 20.01 s.
func TestM13Due(t *testing.T) {
	udps, h := m13NG()
	first, ro, xo := udps[:2], udps[2], udps[3]
	refusal := func(start string) capture.UDP { return sipDatagram(20010, uaBSIP, kamSIP, start, "2 INVITE", "") }
	in, no := sipDatagram(20005, kamSIP, uaBSIP, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "2 INVITE", ""), refusal("SIP/2.0 488 Not Acceptable Here")
	replyTo := func(q capture.UDP) capture.UDP {
		cookie, _, _ := bytes.Cut(q.Payload, []byte(" "))
		return capture.UDP{At: q.At.Add(10 * time.Millisecond), Src: relayNG, Dst: kamNG, Payload: fmt.Appendf(nil, "%s d6:result2:oke", cookie)}
	}
	reply := replyTo(xo)
	noRO, noXO, noXA := "re-INVITE 2: no offer "+h+"-2-...-ro", "re-INVITE 2: no offer "+h+"-2-...-v1-xo", "re-INVITE 2: no answer "+h+"-2-...-v1-xa"
	const noIn = "no re-INVITE 2 to 10.77.0.22:5060"
	for _, tc := range []struct {
		name  string
		udps  []capture.UDP
		stop  int
		lacks string
		want  []string
	}{
		{"no refusal", nil, 30000, "", nil},
		{"only a refusal", []capture.UDP{no}, 20011, "", []string{noRO, noIn}},
		{"only a refusal, legs unknown", []capture.UDP{no}, 20011, "no legs", []string{noRO}},
		{"no restore 1 s after the refusal", []capture.UDP{ro, in, no}, 21010, "", nil},
		{"no restore 1.001 s after the refusal", []capture.UDP{ro, in, no}, 21011, "", []string{noXO}},
		{"no restore after a 408", []capture.UDP{ro, in, refusal("SIP/2.0 408 Request Timeout")}, 30000, "", nil},
		{"no restore after a 481", []capture.UDP{ro, in, refusal("SIP/2.0 481 Call/Transaction Does Not Exist")}, 30000, "", nil},
		{"no reply to the restore's offer", []capture.UDP{ro, in, no, xo}, 30000, "", nil},
		{"a reply only to the refused offer", []capture.UDP{ro, replyTo(ro), in, no, xo}, 30000, "", nil},
		{"a reply only to the restore of re-INVITE 3", []capture.UDP{ro, in, no, xo, udps[6], replyTo(udps[6])}, 40000, "", nil},
		{"no answer 1 s after the reply", []capture.UDP{ro, in, no, xo, reply}, 21030, "", nil},
		{"no answer 1.001 s after the reply", []capture.UDP{ro, in, no, xo, reply}, 21031, "", []string{noXA}},
		{"the whole restore", []capture.UDP{ro, in, no, xo, reply, udps[4]}, 30000, "", nil},
	} {
		r := Run{Bridge: slices.Concat(first, tc.udps), Stop: testTime.Add(time.Duration(tc.stop) * time.Millisecond)}
		reqs, err := requests(r.Bridge, kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatal(err)
		}
		if got := r.due(call{ID: "m13", Lacks: tc.lacks}, reqs, []uint32{2}, nil, kamSIP, uaBSIP, relayNG, restored); !slices.Equal(got, tc.want) {
			t.Errorf("%s: due %q, want %q", tc.name, got, tc.want)
		}
	}
}
