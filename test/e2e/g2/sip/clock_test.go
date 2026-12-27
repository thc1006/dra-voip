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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// probes are the record's lines of probes 1 ms before and after each time
// of at on a VM's clock that is theta ahead of the host's, each 100 us on
// the way.
func probes(theta time.Duration, at ...time.Time) string {
	s := ""
	for _, v := range at {
		for _, d := range []time.Duration{-time.Millisecond, time.Millisecond} {
			t2 := v.Add(d).UnixNano()
			t1 := t2 - int64(theta) - 50_000
			s += fmt.Sprintf("%d %d %d %d %d 0 0 boot-v 1 1\n", t2, t1, t2, t2, t1+100_000)
		}
	}
	return s
}

func TestClockOff(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	mid, bye := t0.Add(15*time.Second), t0.Add(30*time.Second)
	sip := UA{Name: "ua-a", SIP: []SIPLine{{At: t0}, {At: bye}}}
	media := []Packet{{At: t0}, {At: mid}, {At: bye}}
	jump := probes(0, t0) + probes(2*time.Millisecond, mid) + probes(0, bye)
	for _, tc := range []struct {
		name, record string
		ua           UA
		want         time.Duration
		err          string
	}{
		// Each side adds 50 us of the way and 1 ms at the rate bound 0.25.
		{"exact", probes(0, t0, bye), sip, 300 * time.Microsecond, ""},
		{"behind", probes(-3*time.Millisecond, t0, bye), sip, 3300 * time.Microsecond, ""},
		{"ahead", probes(2*time.Millisecond, t0, bye), sip, 2300 * time.Microsecond, ""},
		{"behind at first", probes(-2*time.Millisecond, t0) + probes(0, bye), sip, 2300 * time.Microsecond, ""},
		{"no sip.log, ahead at a sent packet", jump, UA{Out: media}, 2300 * time.Microsecond, ""},
		{"no sip.log, ahead at a received packet", jump, UA{In: media}, 2300 * time.Microsecond, ""},
		{"over the limit", probes(20*time.Millisecond, t0, bye), sip, 20300 * time.Microsecond, "the clock may be off by 20.3ms, want at most 20ms"},
		{"a broken record", "x\n", sip, anyClock, "line 2: "},
		{"the probes end before the BYE", probes(0, t0), sip, anyClock, "at 04:00:30.000: "},
		{"no logs", probes(0, t0, bye), UA{Name: "ua-a"}, anyClock, "no time in its logs"},
	} {
		path := filepath.Join(t.TempDir(), "probe.txt")
		if err := os.WriteFile(path, []byte("host boot-h 1 1\n"+tc.record), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := clockOff(path, tc.ua.times())
		if got != tc.want || (err == nil) != (tc.err == "") || err != nil && !strings.HasPrefix(err.Error(), tc.err) {
			t.Errorf("%s: clockOff() = %v, %v; want %v, %q", tc.name, got, err, tc.want, tc.err)
		}
	}
}

// ua-b's own clock shows a BYE that came too early.
func TestOwnBYE(t *testing.T) {
	t.Parallel()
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

// shift moves the times of r's bridge capture by bridge and those of
// ua-b's logs by b.
func shift(r *Run, bridge, b time.Duration) {
	r.Bridge, r.B.SIP, r.B.In, r.B.Out = slices.Clone(r.Bridge), slices.Clone(r.B.SIP), slices.Clone(r.B.In), slices.Clone(r.B.Out)
	for i := range r.Bridge {
		r.Bridge[i].At = r.Bridge[i].At.Add(bridge)
	}
	for i := range r.B.SIP {
		r.B.SIP[i].At = r.B.SIP[i].At.Add(b)
	}
	for _, ps := range [][]Packet{r.B.In, r.B.Out} {
		for i := range ps {
			ps[i].At = ps[i].At.Add(b)
		}
	}
}

// drop takes the datagrams that gone holds for from r's bridge capture and
// from what its tcpdump counted.
func drop(r *Run, gone func(u capture.UDP) bool) {
	n := len(r.Bridge)
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), gone)
	r.BridgeStats.Frames -= n - len(r.Bridge)
	r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
}

// The 200 in a broken sip.log may not be the first one.
func TestOwnWindowsBroken(t *testing.T) {
	r, c := ng13Run(t)
	r.Unread = map[string]string{"ua-a/out/sip.log": "line 3: broken", "ua-b/out/sip.log": "line 3: broken"}
	got := r.ownWindows(c, ng13Length)
	if a, b := talk(r.A.Out, r.A.In), talk(r.B.Out, r.B.In); got.a != a || got.b != b {
		t.Errorf("broken logs: windows %v and %v, want %v and %v of the media", got.a, got.b, a, b)
	}
}

func TestUntilEnd(t *testing.T) {
	out := []Packet{{SSRC: 7, Seq: 65534, TS: 1<<32 - 320}, {SSRC: 7, Seq: 65535, TS: 1<<32 - 160}}
	in := slices.Concat(out, []Packet{
		{SSRC: 8, Seq: 0, TS: 0},
		{SSRC: 7, Seq: 0, TS: 160}, // not in step
		{SSRC: 7, Seq: 0, TS: 0},
		{SSRC: 7, Seq: 1, TS: 160},
	})
	if got := untilEnd(out, slices.Clone(in)); !slices.Equal(got, in[:4]) {
		t.Errorf("got %v, want %v without what is after the log's last packet", got, in[:4])
	}
	if got := untilEnd(nil, slices.Clone(in)); !slices.Equal(got, in) {
		t.Errorf("an empty log: got %v, want %v", got, in)
	}
}

// dated gives the SIP of r's capture, m01's of a week before, the times of the
// call that began at t0, and drops m01's media.
func dated(r *Run, t0 time.Time) {
	r.Bridge = slices.Clone(r.Bridge)
	i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		return u.Dst == uaASIP && strings.HasPrefix(string(u.Payload), "SIP/2.0 200 OK")
	})
	late := t0.Sub(r.Bridge[i].At)
	drop(r, func(u capture.UDP) bool {
		_, _, err := rtp.Parse(u.Payload)
		return err == nil && u.At.Before(t0.Add(-time.Hour))
	})
	for i, u := range r.Bridge {
		if _, err := sipmsg.Parse(u.Payload); err == nil && u.At.Before(t0.Add(-time.Hour)) {
			r.Bridge[i].At = u.At.Add(late)
		}
	}
}

// Without the clocks each place is judged by its own, with the same result
// however far they are apart, and the SIP and media rows are void too.
func TestUnclocked(t *testing.T) {
	r, c := ng13Run(t)
	t0 := r.A.SIP[3].At
	dated(&r, t0)
	during := func(at time.Time) bool { return at.After(t0.Add(10*time.Second)) && at.Before(t0.Add(20*time.Second)) }
	since := func(at time.Time) bool { return at.After(t0.Add(10 * time.Second)) }
	silent := func(u *UA) {
		u.WAV = slices.Clone(u.WAV)
		clear(u.WAV[2*8000 : 3*8000])
	}
	other := func(r *Run) {
		r.B.In = slices.Clone(r.B.In)
		for i := range r.B.In {
			r.B.In[i].SSRC++
		}
	}
	ahead := func(r *Run) {
		r.B.In = slices.Clone(r.B.In)
		for i, p := range r.B.In {
			if since(p.At) {
				r.B.In[i].TS += 1 << 24
			}
		}
	}
	no200 := func(r *Run) {
		r.A.SIP, r.B.SIP = nil, nil
		r.Unread["ua-a/out/sip.log"], r.Unread["ua-b/out/sip.log"] = "missing or empty", "missing or empty"
		drop(r, func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), "SIP/2.0 200 ") })
	}
	lateMedia := func(r *Run) {
		r.Bridge = nil
		r.Unread["capture/bridge.pcap"] = "missing or empty"
		at := t0.Add(5 * time.Second)
		r.B.SIP = slices.Clone(r.B.SIP)
		r.B.SIP[slices.IndexFunc(r.B.SIP, func(l SIPLine) bool { return l.Method == "ACK" })].At = at
		r.B.In = slices.DeleteFunc(slices.Clone(r.B.In), func(p Packet) bool { return p.At.Before(at) })
		r.A.Out = slices.DeleteFunc(slices.Clone(r.A.Out), func(p Packet) bool { return p.At.After(t0.Add(3 * time.Second)) })
	}
	for n, tc := range []struct {
		name string
		edit func(r *Run)
		want string
		why  string
	}{
		{"a good run", func(*Run) {}, "void holds void holds", ""},
		{"a silent second in ua-a's recording", func(r *Run) { silent(&r.A) }, "void holds fail holds", ""},
		{"a silent second in ua-b's recording", func(r *Run) { silent(&r.B) }, "void holds fail holds", ""},
		{"the relay sends ua-b nothing for 10 s", func(r *Run) {
			drop(r, func(u capture.UDP) bool { return u.Dst == c.Legs.Callee.RTP && during(u.At) })
			r.B.In = slices.DeleteFunc(slices.Clone(r.B.In), func(p Packet) bool { return during(p.At) })
		}, "void holds fail holds", "ua-a/relay-1/ua-b: in the bridge capture, no packet for 10.0"},
		{"the relay sends ua-a nothing from 10 s on", func(r *Run) {
			drop(r, func(u capture.UDP) bool { return u.Dst == c.Legs.Caller.RTP && since(u.At) })
			r.A.In = slices.DeleteFunc(slices.Clone(r.A.In), func(p Packet) bool { return since(p.At) })
		}, "void holds fail holds", "ua-b/relay-1/ua-a: no packet for 1"},
		{"ua-a's log lacks 10 s", func(r *Run) {
			r.A.In = slices.DeleteFunc(slices.Clone(r.A.In), func(p Packet) bool { return during(p.At) })
		}, "void holds fail holds", "ua-b/relay-1/ua-a: no packet for 10.0"},
		{"ua-a's log ends after 10 s", func(r *Run) {
			r.A.In = slices.DeleteFunc(slices.Clone(r.A.In), func(p Packet) bool { return since(p.At) })
		}, "void holds void holds", ""},
		{"ua-a's log of what it sent ends after 10 s", func(r *Run) {
			r.A.Out = slices.DeleteFunc(slices.Clone(r.A.Out), func(p Packet) bool { return since(p.At) })
		}, "void holds void holds", ""},
		{"a capture that lacks 1 s that ua-b logged", func(r *Run) {
			drop(r, func(u capture.UDP) bool {
				return u.Dst == c.Legs.Callee.RTP && during(u.At) && u.At.Before(t0.Add(11*time.Second))
			})
		}, "void holds void holds", ""},
		{"the relay holds a packet for 2 s", func(r *Run) {
			r.Bridge = slices.Clone(r.Bridge)
			relayLate(r, &c, 700, 2*time.Second)
		}, "void holds fail holds", "ua-a/relay-1/ua-b: the relay took up to 2s"},
		{"a changed payload at ua-b after 15 s", func(r *Run) {
			r.B.In = slices.Clone(r.B.In)
			r.B.In[750].Sum = "x"
		}, "void holds fail holds", "payload x"},
		{"only other packets in ua-b's log", other, "void holds fail holds", "was never sent"},
		{"that, and in the capture", func(r *Run) {
			other(r)
			r.Bridge = slices.Clone(r.Bridge)
			for i, u := range r.Bridge {
				if _, _, err := rtp.Parse(u.Payload); err == nil && u.Dst == c.Legs.Callee.RTP {
					r.Bridge[i].Payload = slices.Clone(u.Payload)
					r.Bridge[i].Payload[11]++ // of the SSRC
				}
			}
		}, "void holds fail holds", "was never sent"},
		{"later timestamps in ua-b's log from 10 s on", ahead, "void holds fail holds", "was never sent"},
		{"later timestamps from 10 s on, also in the capture", func(r *Run) {
			ahead(r)
			r.Bridge = slices.Clone(r.Bridge)
			for i, u := range r.Bridge {
				if _, _, err := rtp.Parse(u.Payload); err == nil && u.Dst == c.Legs.Callee.RTP && since(u.At) {
					r.Bridge[i].Payload = slices.Clone(u.Payload)
					r.Bridge[i].Payload[4]++ // of the timestamp
				}
			}
		}, "void holds fail holds", "was never sent"},
		{"no sip.log of ua-a, its log of what it got ends early, and a changed payload at ua-b", func(r *Run) {
			r.A.SIP, r.Unread["ua-a/out/sip.log"] = nil, "missing or empty"
			r.A.In = slices.DeleteFunc(slices.Clone(r.A.In), func(p Packet) bool { return p.At.After(t0.Add(500 * time.Millisecond)) })
			r.B.In = slices.Clone(r.B.In)
			r.B.In[750].Sum = "x"
		}, "void holds fail holds", "payload x"},
		{"media from ua-a to ua-b past the relay", func(r *Run) {
			past := r.Bridge[slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.RelayForCaller.RTP })]
			past.Dst = c.Legs.Callee.RTP
			r.Bridge = append(slices.Clone(r.Bridge), past)
			r.BridgeStats.Frames++
			r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
		}, "void holds fail holds", "content/packets: "},
		{"no sip.log of ua-a and no capture, a silent second in ua-b's recording", func(r *Run) {
			r.A.SIP, r.Bridge = nil, nil
			r.Unread["ua-a/out/sip.log"], r.Unread["capture/bridge.pcap"] = "missing or empty", "missing or empty"
			silent(&r.B)
		}, "void void fail void", ""},
		{"that, and no ACK at ua-b", func(r *Run) {
			r.A.SIP, r.Bridge = nil, nil
			r.Unread["ua-a/out/sip.log"], r.Unread["capture/bridge.pcap"] = "missing or empty", "missing or empty"
			silent(&r.B)
			r.B.SIP = slices.DeleteFunc(slices.Clone(r.B.SIP), func(l SIPLine) bool { return l.Method == "ACK" })
		}, "void void fail void", ""},
		{"an ACK that ua-b got after 20 s, and its log lacks the 10 s before", func(r *Run) {
			r.B.SIP = slices.Clone(r.B.SIP)
			i := slices.IndexFunc(r.B.SIP, func(l SIPLine) bool { return l.Method == "ACK" })
			r.B.SIP[i].At = t0.Add(20 * time.Second)
			r.B.In = slices.DeleteFunc(slices.Clone(r.B.In), func(p Packet) bool { return during(p.At) })
		}, "void holds fail holds", "ua-a/relay-1/ua-b: no packet for 10.0"},
		{"no 200 in any log or the capture", no200, "void holds void holds", ""},
		{"no 200, and a silent second in ua-b's recording", func(r *Run) {
			no200(r)
			silent(&r.B)
		}, "void holds fail holds", ""},
		{"no 200, and ua-a's log lacks 10 s", func(r *Run) {
			no200(r)
			r.A.In = slices.DeleteFunc(slices.Clone(r.A.In), func(p Packet) bool { return during(p.At) })
		}, "void holds fail holds", "ua-b/relay-1/ua-a: no packet for 10.0"},
		{"no ACK in the capture, and the relay sends ua-b nothing for 10 s", func(r *Run) {
			drop(r, func(u capture.UDP) bool {
				return strings.HasPrefix(string(u.Payload), "ACK ") || u.Dst == c.Legs.Callee.RTP && during(u.At)
			})
			r.B.In = slices.DeleteFunc(slices.Clone(r.B.In), func(p Packet) bool { return during(p.At) })
		}, "void holds fail holds", "ua-a/relay-1/ua-b: in the bridge capture, no packet for 10.0"},
		{"no 200, and ua-a's log of what it sent ends after 10 s", func(r *Run) {
			no200(r)
			r.A.Out = slices.DeleteFunc(slices.Clone(r.A.Out), func(p Packet) bool { return since(p.At) })
		}, "void holds void holds", ""},
		{"no 200, and other packets reach ua-b from 10 s on", func(r *Run) {
			no200(r)
			r.B.In = slices.Clone(r.B.In)
			for i, p := range r.B.In {
				if since(p.At) {
					r.B.In[i].SSRC++
				}
			}
		}, "void holds fail holds", "was never sent"},
		{"a sip.log of ua-b without its 200, and a silent second in its recording", func(r *Run) {
			r.B.SIP = slices.Delete(slices.Clone(r.B.SIP), 2, 3)
			silent(&r.B)
		}, "void holds fail holds", ""},
		{"ua-b's log lacks the first 5 s", func(r *Run) {
			r.B.In = slices.DeleteFunc(slices.Clone(r.B.In), func(p Packet) bool { return p.At.Before(t0.Add(5 * time.Second)) })
		}, "void holds fail holds", "ua-a/relay-1/ua-b: no packet for "},
		{"ua-a got ua-b's 200 after 5 s", func(r *Run) {
			r.B.SIP = slices.Clone(r.B.SIP)
			r.B.SIP[2].At = r.B.SIP[2].At.Add(-5 * time.Second)
		}, "void holds void holds", ""},
		{"no capture, and ua-b got the ACK and media only after ua-a's log of what it sent ends", lateMedia, "void void void void", ""},
		{"that, and no sip.log of ua-a", func(r *Run) {
			lateMedia(r)
			r.A.SIP, r.Unread["ua-a/out/sip.log"] = nil, "missing or empty"
		}, "void void void void", ""},
		{"ua-a got ua-b's 200 after 5 s, and ua-b's log of what it sent ends after 25 s", func(r *Run) {
			r.B.SIP = slices.Clone(r.B.SIP)
			r.B.SIP[2].At = r.B.SIP[2].At.Add(-5 * time.Second)
			r.B.Out = slices.DeleteFunc(slices.Clone(r.B.Out), func(p Packet) bool { return p.At.After(t0.Add(25 * time.Second)) })
		}, "void holds void holds", ""},
		{"a broken sip.log of ua-b with a copy of its 200 that it sent 3 s later", func(r *Run) {
			r.Unread["ua-b/out/sip.log"] = "line 3: broken"
			r.B.SIP = slices.Clone(r.B.SIP)
			r.B.SIP[2].At = r.B.SIP[2].At.Add(3 * time.Second)
		}, "void holds void holds", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for j, k := range []struct {
				record, why string
				clock, b    time.Duration
			}{
				{"clock/probe-ua-1.txt", "missing or empty", anyClock, time.Hour},
				{"clock/probe-ua-2.txt", "missing or empty", anyClock, -time.Hour},
				{"clock/probe-ua-2.txt", "the clock may be off by 20.3ms, want at most 20ms", 21 * time.Millisecond, 0},
			} {
				// Two cases have each record, and M13; the others the first one.
				if n > 1 && j > 0 {
					continue
				}
				run := r
				run.Clock, run.Unread = k.clock, map[string]string{k.record: k.why}
				tc.edit(&run)
				shift(&run, k.b/2, k.b)
				obs, _ := NG13(run)
				if got := resultsOf(obs); got != tc.want || !strings.Contains(fmt.Sprint(obs[0].Reasons, obs[2].Reasons), tc.why) {
					t.Errorf("%s: NG13 %s, want %s for %q: %.700q", k.record, got, tc.want, tc.why, obs)
				}
				named := []g1.Observation{obs[0], obs[2]}
				if n < 2 {
					m13, _ := M13(run, nil)
					if m13[2].Result != obs[2].Result {
						t.Errorf("%s: m13-media %s, want %s as for NG13", k.record, m13[2].Result, obs[2].Result)
					}
					named = append(named, m13[0], m13[2])
				}
				for _, o := range named {
					if !strings.Contains(fmt.Sprint(o.Reasons), k.record+": "+k.why) {
						t.Errorf("%s: %s %.300q, want the record named", k.record, o.Kind, o.Reasons)
					}
				}
			}
		})
	}
}
