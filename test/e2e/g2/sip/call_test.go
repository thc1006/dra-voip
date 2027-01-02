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
	"encoding/binary"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// m01Run returns a run of G0b's recorded m01 call, with its BYE moved to
// M13's length and the approved oracle's g0b batch, and the call as open
// finds it.
func m01Run(t *testing.T) (Run, call) {
	t.Helper()
	udps, st, err := capture.ReadUDP(filepath.Join("..", "..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := oracle.LoadByHash("d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0b")
	if err != nil {
		t.Fatal(err)
	}
	r := Run{Topology: topology.G0b(), A: UA{Name: "ua-a", Exit: "0"}, B: UA{Name: "ua-b", Exit: "0"}, Bridge: udps, BridgeStats: st,
		BridgeStderr: tcpdumpStderr(st.Frames, st.Frames, 0), Params: p, Batch: b}
	r = byeAfter(r, m13Length)
	c, err := r.open(m13Length)
	if err != nil {
		t.Fatal(err)
	}
	return r, c
}

// byeAfter returns r whose bridge capture has the BYE d after the first 200
// to ua-a, and as much later what followed it within a second.
func byeAfter(r Run, d time.Duration) Run {
	r.Bridge = slices.Clone(r.Bridge)
	at := func(dst netip.AddrPort, start string) time.Time {
		return r.Bridge[slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == dst && bytes.HasPrefix(u.Payload, []byte(start)) })].At
	}
	bye := at(kamSIP, "BYE ")
	later := at(uaASIP, "SIP/2.0 200 OK").Add(d).Sub(bye)
	for i, u := range r.Bridge {
		if after := u.At.Sub(bye); after >= 0 && after < time.Second {
			r.Bridge[i].At = u.At.Add(later)
		}
	}
	return r
}

// answeredAt returns r whose bridge capture has the first 200 to ua-a at at,
// and the call's SIP messages up to a second after it moved with it.
func answeredAt(r Run, at time.Time) Run {
	r.Bridge = slices.Clone(r.Bridge)
	ok := r.Bridge[slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		return u.Dst == uaASIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200 OK"))
	})].At
	for i, u := range r.Bridge {
		if _, err := sipmsg.Parse(u.Payload); err == nil && u.At.Before(ok.Add(time.Second)) {
			r.Bridge[i].At = at.Add(u.At.Sub(ok))
		}
	}
	return r
}

// tcpdumpStderr is what tcpdump prints on stderr as it stops with these
// counts.
func tcpdumpStderr(captured, received, kernel int) string {
	return fmt.Sprintf("tcpdump: listening on podman1, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"+
		"%d packets captured\n%d packets received by filter\n%d packets dropped by kernel\n", captured, received, kernel)
}

// recordings has a func() []int16 for each playfile.Spec.
var recordings sync.Map

// recorded returns what the peer records of play without the first three
// packets. It is built once; the caller may change its copy.
func recorded(play playfile.Spec) []int16 {
	build, _ := recordings.LoadOrStore(play, sync.OnceValue(func() []int16 {
		return playfile.Reference(playfile.Build(play))[480:]
	}))
	return slices.Clone(build.(func() []int16)())
}

// scripted sets the media of r's UAs: from t0, each sends its play file
// of n seconds, and the other gets all but the first three packets 5 ms
// later and records them.
func scripted(r *Run, t0 time.Time, n int) {
	r.A.Play = playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: n}
	r.B.Play = playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: n}
	r.A.WAV = recorded(r.B.Play)
	r.B.WAV = recorded(r.A.Play)
	talked(r, t0, n)
}

// talked sets the packet logs of scripted, without the recordings.
func talked(r *Run, t0 time.Time, n int) {
	r.A.Out, r.A.In, r.B.Out, r.B.In = nil, nil, nil, nil
	for i, d := range []struct{ s, h *UA }{{&r.A, &r.B}, {&r.B, &r.A}} {
		for k := range n * 50 {
			p := Packet{At: t0.Add(time.Duration(k) * 20 * time.Millisecond), SSRC: uint32(i + 7), Seq: uint16(k), TS: uint32(160 * k), Sum: fmt.Sprint(k)}
			d.s.Out = append(d.s.Out, p)
			if k >= 3 {
				p.At = p.At.Add(5 * time.Millisecond)
				d.h.In = append(d.h.In, p)
			}
		}
	}
}

// bridged adds the RTP of r's UAs' logs to its bridge capture and to the
// frames its tcpdump captured: each packet sent to the relay as the
// sender logged it and relayed to the receiver 1 ms later.
func bridged(r *Run, l judge.Legs) {
	r.Bridge = slices.Clone(r.Bridge)
	for _, d := range []struct {
		s                     UA
		from, up, relay, down netip.AddrPort
	}{{r.A, l.Caller.RTP, l.RelayForCaller.RTP, l.RelayForCallee.RTP, l.Callee.RTP}, {r.B, l.Callee.RTP, l.RelayForCallee.RTP, l.RelayForCaller.RTP, l.Caller.RTP}} {
		for _, p := range d.s.Out {
			b := rtpHeader(p)
			r.Bridge = append(r.Bridge, capture.UDP{At: p.At, Src: d.from, Dst: d.up, Payload: b},
				capture.UDP{At: p.At.Add(time.Millisecond), Src: d.relay, Dst: d.down, Payload: b})
		}
	}
	r.BridgeStats.Frames += 2 * (len(r.A.Out) + len(r.B.Out))
	r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
}

func rtpHeader(p Packet) []byte {
	return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint16([]byte{0x80, 0}, p.Seq), p.TS), p.SSRC)
}

// relayLate moves the bridge capture's copy of ua-a's packet k relayed to
// ua-b to d after ua-a sent it.
func relayLate(r *Run, c *call, k int, d time.Duration) {
	i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		return u.Dst == c.Legs.Callee.RTP && u.At.Equal(r.A.Out[k].At.Add(time.Millisecond))
	})
	r.Bridge[i].At = r.A.Out[k].At.Add(d)
}

// onRelay fills r's capture on the relay from its bridge capture: the
// relay gets each packet 0.2 ms after the bridge, and sends it 0.3 ms
// before.
func onRelay(r *Run, c *call) {
	for _, u := range r.Bridge {
		if u.Dst == c.Legs.RelayForCaller.RTP || u.Dst == c.Legs.RelayForCallee.RTP {
			u.At = u.At.Add(200 * time.Microsecond)
		} else {
			u.At = u.At.Add(-300 * time.Microsecond)
		}
		r.OnRelay = append(r.OnRelay, u)
	}
}

func TestOpen(t *testing.T) {
	r, c := m01Run(t)
	if c.ID != "LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ" || c.Relay.Name != "relay-1" || c.Keys["from-tag"] != "qcomynDy4VIVhBBRHUZunPjgcxO21G0K" ||
		c.Legs.RelayForCaller.RTP != netip.MustParseAddrPort("10.77.0.11:20046") || results(c.Captured) != "sdp holds, sdp holds, packets holds" {
		t.Errorf("open = %+v, want call LUHlm1gO... on relay-1 with ua-a's port 20046 and capture judgments that hold", c)
	}
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200 OK")) })
	if _, err := r.open(m13Length); err == nil {
		t.Error("open of a capture without a 200: got no error")
	}
}

func TestCutUnread(t *testing.T) {
	r, _ := ng13Run(t)
	for _, f := range []string{"ua-a/out/sip.log", "ua-a/out/exit-status"} {
		r.Unread = map[string]string{f: "broken"}
		if a, b := r.cut(r.A), r.cut(r.B); !slices.Equal(a, []string{f + ": broken"}) || b != nil {
			t.Errorf("%s unread: ua-a's log %q, ua-b's %q; want only ua-a's cut, for that", f, a, b)
		}
	}
}

// unread returns r without its bridge capture.
func unread(r Run) Run {
	r.Bridge, r.BridgeStats, r.BridgeStderr = nil, capture.Stats{}, ""
	r.Unread = map[string]string{"capture/bridge.pcap": "missing or empty"}
	return r
}

// noTopology returns r without its topology.json.
func noTopology(r Run) Run {
	r.Topology, r.Unread = topology.Topology{}, map[string]string{"topology.json": "missing or empty"}
	return r
}

// without returns r whose bridge capture lacks each datagram that starts
// with prefix.
func without(r Run, prefix string) Run {
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte(prefix)) })
	return r
}

// stopB has ua-b send nothing for 320 ms, and the relay so neither.
func stopB(r *Run, c *call) {
	const d = 320 * time.Millisecond
	from := r.B.Out[r.A.In[116].Seq-r.B.Out[0].Seq].At
	for i := 116; i < len(r.A.In); i++ {
		r.A.In[i].At = r.A.In[i].At.Add(d)
	}
	for i, p := range r.B.Out {
		if !p.At.Before(from) {
			r.B.Out[i].At = p.At.Add(d)
		}
	}
	for i, u := range r.Bridge {
		if (u.Dst == c.Legs.Caller.RTP || u.Dst == c.Legs.RelayForCallee.RTP) && !u.At.Before(from) {
			r.Bridge[i].At = u.At.Add(d)
		}
	}
}

// sdpToB is a re-INVITE of c to ua-b at at, with old in it replaced.
func sdpToB(r *Run, c *call, at time.Time, old, repl string) capture.UDP {
	b, _ := r.Topology.UA("ua-b")
	sdp := "v=0\r\no=- 1 2 IN IP4 10.89.0.1\r\ns=-\r\nc=IN IP4 10.89.0.1\r\nt=0 0\r\nm=audio 4000 RTP/AVP 0\r\na=sendrecv\r\n"
	msg := "INVITE sip:ua-b SIP/2.0\r\nFrom: <sip:ua-a>;tag=a\r\nTo: <sip:ua-b>;tag=b\r\nCall-ID: " + c.ID +
		"\r\nCSeq: 2 INVITE\r\nContent-Type: application/sdp\r\n\r\n" + sdp
	return capture.UDP{At: at, Dst: netip.AddrPortFrom(b.IP, r.Topology.SIPPort), Payload: []byte(strings.Replace(msg, old, repl, 1))}
}

// answerOf is the answer status, without a body, of the UA that got u, a
// re-INVITE of sdpToB, to its request cseq.
func answerOf(u capture.UDP, status, cseq string) capture.UDP {
	_, rest, _ := strings.Cut(string(u.Payload), "\r\n")
	head, _, _ := strings.Cut(rest, "Content-Type")
	head = strings.Replace(head, "2 INVITE", cseq, 1)
	return capture.UDP{At: u.At.Add(time.Millisecond), Src: u.Dst, Payload: []byte("SIP/2.0 " + status + "\r\n" + head + "\r\n")}
}

func TestMedia(t *testing.T) {
	r, c := m01Run(t)
	t0 := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	const ownStop = "ua-b/relay-1/ua-a: in the bridge capture, no packet for 340ms from 04:00:02.361, but ua-b sent the relay no packet for 340ms from 04:00:02.360; " +
		"ua-b/relay-1/ua-a: no packet for 340ms from 04:00:02.365, but ua-b sent the relay no packet for 340ms from 04:00:02.360"
	const (
		answered = ", as ua-a asked: its 200 to INVITE that ua-b got at 04:00:02.350 has a=sendonly"
		changed  = ", as ua-b's INVITE with a=sendrecv reached ua-a with a=recvonly, and the 200 to it at 04:00:02.350 has a=sendonly"
	)
	const asks = ", as ua-a asked: its INVITE that ua-b got at 04:00:02.350 has a=inactive"
	const (
		noWAV        = "ua-b/relay-1/ua-a: ua-a/out/recv.wav: missing"
		resumeAt     = "ua-b/relay-1/ua-a: ua-a sent ua-b a resume with a=sendrecv at 04:00:02.690"
		lostFragment = "the bridge capture has 1 fragments not put together"
		relayStops   = "ua-b/relay-1/ua-a: in the bridge capture, no packet for 420ms from 04:00:02.701; ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.705, and packets of the bridge capture that ua-b sent the relay then: 21"
		unanswered   = resumeAt + ", and ua-b got it at 04:00:02.690 but the capture has no answer to it"
		tookLong     = "ua-b/relay-1/ua-a: ua-a sent ua-b a resume with a=sendrecv at 04:00:02.370, and ua-b got it at 04:00:02.690, 320ms later"
	)
	noted := func(note string) string {
		return strings.ReplaceAll(ownStop, "from 04:00:02.360", "from 04:00:02.360"+note)
	}
	asked := func(at, ask string) string {
		why := ", as the INVITE at " + at + " asked ua-b to send nothing: ua-b got " + ask + ", ua-a sent a=sendrecv"
		return "ua-b/relay-1/ua-a: in the bridge capture, no packet for 340ms from 04:00:02.361" + why + "; ua-b/relay-1/ua-a: no packet for 340ms from 04:00:02.365" + why
	}
	// fromA is u, a message to ua-b, as ua-a sent it, with old replaced.
	fromA := func(r *Run, u capture.UDP, old, repl string) capture.UDP {
		a, _ := r.Topology.UA("ua-a")
		u.Src, u.Dst = netip.AddrPortFrom(a.IP, r.Topology.SIPPort), netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort)
		u.Payload = []byte(strings.Replace(string(u.Payload), old, repl, 1))
		return u
	}
	// answerB is stopB with a 200 to a re-INVITE of ua-b, which ua-a sent
	// with the body sent and ua-b got with none.
	answerB := func(sent string) func(*Run, *call) {
		return func(r *Run, c *call) {
			stopB(r, c)
			u := sdpToB(r, c, t0.Add(2350*time.Millisecond), "", "")
			u.Payload = answerOf(u, "200 OK", "2 INVITE").Payload
			r.Bridge = append(r.Bridge, fromA(r, u, "\r\n\r\n", sent+"\r\n\r\n"), u)
		}
	}
	// heldB is stopB with a planned hold of ua-a with a=inactive that ua-b
	// got with got from ms after t0, and its resume from resume. ua-b's 200
	// to the resume and to the hold come before them.
	heldB := func(ms, resume int, got string) func(*Run, *call) {
		return func(r *Run, c *call) {
			stopB(r, c)
			c.Holds = []uint32{2}
			hold := sdpToB(r, c, t0.Add(time.Duration(ms)*time.Millisecond), "a=sendrecv", "a=inactive")
			next := sdpToB(r, c, t0.Add(time.Duration(resume)*time.Millisecond), "CSeq: 2 ", "CSeq: 4 ")
			r.Bridge = append(r.Bridge, answerOf(next, "200 OK", "2 INVITE"), answerOf(hold, "200 OK", "2 INVITE"), fromA(r, hold, "", ""), hold)
			r.Bridge[len(r.Bridge)-1].Payload = []byte(strings.Replace(string(hold.Payload), "a=inactive", got, 1))
			r.Bridge = append(r.Bridge, fromA(r, next, "", ""), next)
		}
	}
	// drop has the relay send ua-a nothing from from to to.
	drop := func(r *Run, c *call, from, to time.Time) {
		in := func(at time.Time) bool { return at.After(from) && at.Before(to) }
		r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.Caller.RTP && in(u.At) })
		r.A.In = slices.DeleteFunc(r.A.In, func(p Packet) bool { return in(p.At) })
		r.A.WAV, r.Unread = nil, map[string]string{"ua-a/out/recv.wav": "missing"}
	}
	// lateB is heldB with a resume that took 320 ms.
	lateB := func(r *Run, c *call) {
		heldB(2350, 2690, "a=inactive")(r, c)
		r.Bridge[len(r.Bridge)-2].At = t0.Add(2370 * time.Millisecond)
	}
	// quietB has ua-b, and so the relay, send nothing from from to to.
	quietB := func(r *Run, c *call, from, to time.Time) {
		drop(r, c, from, to)
		in := func(at time.Time) bool { return at.After(from) && at.Before(to) }
		r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.RelayForCallee.RTP && in(u.At) })
		r.B.Out = slices.DeleteFunc(r.B.Out, func(p Packet) bool { return in(p.At) })
	}
	// neverB is heldB, but ua-b sends nothing after the resume either.
	neverB := func(r *Run, c *call) {
		heldB(2350, 2690, "a=inactive")(r, c)
		quietB(r, c, t0.Add(2690*time.Millisecond), t0.Add(time.Hour))
	}
	// noAnswer is heldB without ua-b's 200 to the resume, and the relay
	// stops after ua-b sent again.
	noAnswer := func(r *Run, c *call) {
		heldB(2350, 2690, "a=inactive")(r, c)
		r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-6, len(r.Bridge)-5)
		drop(r, c, t0.Add(2710*time.Millisecond), t0.Add(3110*time.Millisecond))
	}
	// offerB is stopB with a re-INVITE of ua-b with a=sendrecv, which
	// reached ua-a with got, and ua-a's 200 with a=sendonly. ua-b sent it
	// with own instead of a=sendrecv. The capture lacks the side that is "".
	offerB := func(own, got string) func(*Run, *call) {
		return func(r *Run, c *call) {
			stopB(r, c)
			at := t0.Add(2349 * time.Millisecond)
			ok := sdpToB(r, c, at.Add(time.Millisecond), "INVITE sip:ua-b SIP/2.0", "SIP/2.0 200 OK")
			ok.Payload = []byte(strings.Replace(string(ok.Payload), "a=sendrecv", "a=sendonly", 1))
			fromPeer := fromA(r, ok, "", "")
			sent, reached := sdpToB(r, c, at, "a=sendrecv", own), sdpToB(r, c, at, "a=sendrecv", got)
			sent.Src, sent.Dst = ok.Dst, fromPeer.Dst
			reached.Src, reached.Dst = fromPeer.Dst, fromPeer.Src
			if own != "" {
				r.Bridge = append(r.Bridge, sent)
			}
			if got != "" {
				r.Bridge = append(r.Bridge, reached)
			}
			r.Bridge = append(r.Bridge, fromPeer, ok)
		}
	}
	// toldB is stopB with a re-INVITE to ua-b ms after t0, in which old
	// was replaced after ua-a sent it, and ua-b's 200 before them.
	toldB := func(ms int, old, repl string) func(*Run, *call) {
		return func(r *Run, c *call) {
			stopB(r, c)
			at := t0.Add(time.Duration(ms) * time.Millisecond)
			offer := sdpToB(r, c, at, "", "")
			r.Bridge = append(r.Bridge, answerOf(offer, "200 OK", "2 INVITE"), fromA(r, offer, "", ""), sdpToB(r, c, at, old, repl))
		}
	}
	for _, tc := range []struct {
		name               string
		edit               func(r *Run, c *call)
		fails, void, notes string
	}{
		{"both directions", func(*Run, *call) {}, "", "", ""},
		{"a silent second", func(r *Run, _ *call) { clear(r.B.WAV[2*8000-480 : 3*8000-480]) }, "ua-a/relay-1/ua-b: acceptance-limit/p-percent", "", ""},
		{"a late relayed packet", func(r *Run, c *call) { relayLate(r, c, 100, 21*time.Millisecond) },
			"ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms", "", ""},
		{"relayed at the bound", func(r *Run, c *call) { relayLate(r, c, 100, 17776*time.Microsecond) }, "", "", ""},
		{"relayed late before the window", func(r *Run, c *call) { relayLate(r, c, 10, 21*time.Millisecond) }, "", "", ""},
		{"sent before the window and relayed late in it", func(r *Run, c *call) { relayLate(r, c, 49, 21*time.Millisecond) }, "", "", ""},
		{"relayed late after the window", func(r *Run, c *call) { relayLate(r, c, 249, 21*time.Millisecond) },
			"ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms", "", ""},
		{"sent at the window's start and relayed late", func(r *Run, c *call) { relayLate(r, c, 50, 21*time.Millisecond) },
			"ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms", "", ""},
		{"sent at the window's end and relayed late", func(r *Run, c *call) { relayLate(r, c, 250, 21*time.Millisecond) },
			"ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms", "", ""},
		{"sent after the window and relayed late", func(r *Run, c *call) { relayLate(r, c, 260, 21*time.Millisecond) }, "", "", ""},
		{"a capture cut off", func(r *Run, _ *call) { r.BridgeStats.IncompleteTail = true }, "",
			"ua-a/relay-1/ua-b: the bridge capture ends inside a record; ua-b/relay-1/ua-a: the bridge capture ends inside a record", ""},
		{"frames cut short", func(r *Run, _ *call) { r.BridgeStats.Truncated = 1 }, "",
			"ua-a/relay-1/ua-b: the bridge capture has 1 frames cut short; ua-b/relay-1/ua-a: the bridge capture has 1 frames cut short", ""},
		{"fragments not put together", func(r *Run, _ *call) { r.BridgeStats.FragmentsDropped = 2 }, "",
			"ua-a/relay-1/ua-b: the bridge capture has 2 fragments not put together; ua-b/relay-1/ua-a: the bridge capture has 2 fragments not put together", ""},
		{"a late relayed packet in a capture cut off", func(r *Run, c *call) {
			relayLate(r, c, 100, 21*time.Millisecond)
			r.BridgeStats.IncompleteTail = true
		}, "ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms",
			"ua-b/relay-1/ua-a: the bridge capture ends inside a record", ""},
		{"a late relayed packet and frames cut short", func(r *Run, c *call) {
			relayLate(r, c, 100, 21*time.Millisecond)
			r.BridgeStats.Truncated = 1
		}, "ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms",
			"ua-b/relay-1/ua-a: the bridge capture has 1 frames cut short", ""},
		{"kernel drops", func(r *Run, _ *call) { r.BridgeStderr = tcpdumpStderr(6046, 6047, 1) }, "",
			"ua-a/relay-1/ua-b: the bridge capture: tcpdump kernel drop count is 1; " +
				"ua-b/relay-1/ua-a: the bridge capture: tcpdump kernel drop count is 1", ""},
		{"no drop count", func(r *Run, _ *call) {
			r.BridgeStderr = "tcpdump: listening on podman1\n5 packets captured\n5 packets received by filter\n"
		}, "",
			"ua-a/relay-1/ua-b: the bridge capture: tcpdump printed no kernel drop count; " +
				"ua-b/relay-1/ua-a: the bridge capture: tcpdump printed no kernel drop count", ""},
		{"interface drops", func(r *Run, _ *call) {
			r.BridgeStderr = tcpdumpStderr(6046, 6046, 0) + "2 packets dropped by interface\n"
		}, "",
			"ua-a/relay-1/ua-b: the bridge capture: tcpdump interface drop count is 2; " +
				"ua-b/relay-1/ua-a: the bridge capture: tcpdump interface drop count is 2", ""},
		{"a packet received but not captured", func(r *Run, _ *call) { r.BridgeStderr = tcpdumpStderr(6046, 6047, 0) }, "",
			"ua-a/relay-1/ua-b: the bridge capture: tcpdump's filter received 6047 packets for 6046 captured, 0 copies of loopback packets and 0 from before the filter: +1; " +
				"ua-b/relay-1/ua-a: the bridge capture: tcpdump's filter received 6047 packets for 6046 captured, 0 copies of loopback packets and 0 from before the filter: +1", ""},
		{"fewer frames than captured", func(r *Run, _ *call) { r.BridgeStats.Frames-- }, "",
			"ua-a/relay-1/ua-b: the bridge capture holds 5288 frames, tcpdump captured 5289; " +
				"ua-b/relay-1/ua-a: the bridge capture holds 5288 frames, tcpdump captured 5289", ""},
		{"more frames than captured", func(r *Run, _ *call) { r.BridgeStats.Frames++ }, "",
			"ua-a/relay-1/ua-b: the bridge capture holds 5290 frames, tcpdump captured 5289; " +
				"ua-b/relay-1/ua-a: the bridge capture holds 5290 frames, tcpdump captured 5289", ""},
		{"two statistics", func(r *Run, _ *call) { r.BridgeStderr = tcpdumpStderr(6046, 6046, 0) + "6046 packets captured\n" }, "",
			"ua-a/relay-1/ua-b: the bridge capture: more than one tcpdump \"captured\" count; " +
				"ua-b/relay-1/ua-a: the bridge capture: more than one tcpdump \"captured\" count", ""},
		{"a late relayed packet and kernel drops", func(r *Run, c *call) {
			relayLate(r, c, 100, 21*time.Millisecond)
			r.BridgeStderr = tcpdumpStderr(6046, 6047, 1)
		}, "ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms",
			"ua-b/relay-1/ua-a: the bridge capture: tcpdump kernel drop count is 1", ""},
		{"a capture on the relay", onRelay, "", "", "ua-a/relay-1/ua-b: on its own interface the relay took up to 500µs, over 200 packets; " +
			"ua-b/relay-1/ua-a: on its own interface the relay took up to 500µs, over 200 packets"},
		{"a capture on the relay and no log of ua-a", func(r *Run, c *call) {
			onRelay(r, c)
			r.A.Out = r.A.Out[:40]
		}, "", "ua-a/relay-1/ua-b: ua-a/out/rtp-out.tsv ends at 04:00:00.780, and the bridge capture has a packet at 04:00:01.100",
			"ua-a/relay-1/ua-b: on its own interface the relay took up to 500µs, over 200 packets; " +
				"ua-b/relay-1/ua-a: on its own interface the relay took up to 500µs, over 200 packets"},
		{"nothing relayed to ua-a", func(r *Run, c *call) {
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.Caller.RTP })
		}, "", "ua-b/relay-1/ua-a: in the bridge capture, no packet for 4s from 04:00:01.000, but the UA logged packets there that the capture lacks; ua-b/relay-1/ua-a: the bridge capture shows no packet both sent to the relay and relayed", ""},
		{"a broken relay.pcap", func(r *Run, _ *call) {
			r.Unread = map[string]string{"capture/relay.pcap": "not a capture file"}
		}, "", "", "capture/relay.pcap: not a capture file"},
		{"no rtp-in.tsv of ua-b", func(r *Run, _ *call) {
			r.B.In, r.Unread = nil, map[string]string{"ua-b/out/rtp-in.tsv": "missing"}
		}, "", "ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv: missing", ""},
		{"rtp-in.tsv of ua-b cut after a wrong payload", func(r *Run, _ *call) {
			r.B.In, r.Unread = r.B.In[:100], map[string]string{"ua-b/out/rtp-in.tsv": "line 101 is cut short"}
			r.B.In[60].Sum = "x"
		}, "ua-a/relay-1/ua-b: packet 63 of SSRC 7 arrived with payload type 0 and payload x, sent with 0 and 63",
			"ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv: line 101 is cut short", ""},
		{"no rtp-in.tsv of ua-b and a late relayed packet", func(r *Run, c *call) {
			r.B.In, r.Unread = nil, map[string]string{"ua-b/out/rtp-in.tsv": "missing"}
			relayLate(r, c, 100, 21*time.Millisecond)
		}, "ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms",
			"ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv: missing", ""},
		{"a broken line in rtp-out.tsv of ua-b", func(r *Run, _ *call) {
			r.B.Out, r.Unread = slices.Delete(r.B.Out, 100, 101), map[string]string{"ua-b/out/rtp-out.tsv": "line 101"}
		}, "", "ua-b/relay-1/ua-a: ua-b/out/rtp-out.tsv: line 101", ""},
		{"the same, and a changed payload", func(r *Run, _ *call) {
			r.B.Out, r.Unread = slices.Delete(r.B.Out, 100, 101), map[string]string{"ua-b/out/rtp-out.tsv": "line 101"}
			r.A.In[60].Sum = "x"
		}, "ua-b/relay-1/ua-a: packet 63 of SSRC 8 arrived with payload type 0 and payload x, sent with 0 and 63", "ua-b/relay-1/ua-a: ua-b/out/rtp-out.tsv: line 101", ""},
		{"no rtp-out.tsv of ua-b and a gap", func(r *Run, _ *call) {
			r.B.Out, r.Unread = nil, map[string]string{"ua-b/out/rtp-out.tsv": "missing"}
			r.A.In = slices.Delete(r.A.In, 100, 120)
		}, "ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.045, and packets of the bridge capture there that its log lacks: 20", "ua-b/relay-1/ua-a: ua-b/out/rtp-out.tsv: missing", ""},
		{"no recv.wav of ua-a and a payload", func(r *Run, _ *call) {
			r.A.WAV, r.Unread = nil, map[string]string{"ua-a/out/recv.wav": "missing"}
			r.A.In[60].Sum = "x"
		}, "ua-b/relay-1/ua-a: packet 63 of SSRC 8 arrived with payload type 0 and payload x, sent with 0 and 63", "ua-b/relay-1/ua-a: ua-a/out/recv.wav: missing", ""},
		{"a packet late at the UA", func(r *Run, _ *call) { r.B.In[100].At = r.B.In[100].At.Add(14 * time.Millisecond) },
			"", "", "ua-a/relay-1/ua-b: from the UA's log to its peer's, packet 103 of SSRC 7 took 19ms, want 0 to 17.776ms within 1ms"},
		{"late before the window", func(r *Run, _ *call) { r.B.In[0].At = r.B.In[0].At.Add(30 * time.Millisecond) }, "", "", ""},
		{"a gap", func(r *Run, _ *call) { r.A.In = slices.Delete(r.A.In, 100, 120) },
			"ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.045, and packets of the bridge capture there that its log lacks: 20", "", ""},
		{"packets read late", func(r *Run, _ *call) {
			for i := 100; i < 120; i++ {
				r.A.In[i].At = r.A.In[120].At
			}
		}, "", "ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.045, but at most 20ms without one in the bridge capture, 400ms less: the UA read them late",
			"ua-b/relay-1/ua-a: from the UA's log to its peer's, packet 103 of SSRC 8 took 405ms, want 0 to 20.8735ms within 1ms"},
		{"packets read late, a fragment lost", func(r *Run, _ *call) {
			for i := 100; i < 120; i++ {
				r.A.In[i].At = r.A.In[120].At
			}
			r.BridgeStats.FragmentsDropped = 1
		}, "ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.045, and packets of the bridge capture that ua-b sent the relay then: 21",
			"ua-a/relay-1/ua-b: the bridge capture has 1 fragments not put together; ua-b/relay-1/ua-a: the bridge capture has 1 fragments not put together",
			"ua-b/relay-1/ua-a: from the UA's log to its peer's, packet 103 of SSRC 8 took 405ms, want 0 to 20.8735ms within 1ms"},
		{"no ports known and no log", func(r *Run, c *call) {
			c.Lacks, c.Legs = "no answer", judge.Legs{}
			r.A.In, r.B.In = nil, nil
			r.Unread = map[string]string{"ua-a/out/rtp-in.tsv": "missing", "ua-b/out/rtp-in.tsv": "missing"}
		}, "", "ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv: missing; ua-a/relay-1/ua-b: the relay's address is not known; ua-a/relay-1/ua-b: no answer; " +
			"ua-b/relay-1/ua-a: ua-a/out/rtp-in.tsv: missing; ua-b/relay-1/ua-a: the relay's address is not known; ua-b/relay-1/ua-a: no answer", ""},
		{"no ports known", func(r *Run, c *call) {
			c.Lacks, c.Legs = "no answer", judge.Legs{}
		}, "", "ua-a/relay-1/ua-b: the relay's address is not known; ua-a/relay-1/ua-b: no answer; " +
			"ua-b/relay-1/ua-a: the relay's address is not known; ua-b/relay-1/ua-a: no answer", ""},
		{"no ports known and one log missing", func(r *Run, c *call) {
			c.Lacks, c.Legs = "no answer", judge.Legs{}
			r.A.In = nil
			r.Unread = map[string]string{"ua-a/out/rtp-in.tsv": "missing"}
		}, "", "ua-a/relay-1/ua-b: the relay's address is not known; ua-a/relay-1/ua-b: no answer; " +
			"ua-b/relay-1/ua-a: ua-a/out/rtp-in.tsv: missing; ua-b/relay-1/ua-a: the relay's address is not known; ua-b/relay-1/ua-a: no answer", ""},
		{"ua-b stops sending", stopB, "", ownStop, ""},
		{"ua-b told to send nothing", toldB(2350, "a=sendrecv", "a=inactive"), asked("04:00:02.350", "a=inactive"), "", ""},
		{"ua-b told to only receive", toldB(2350, "a=sendrecv", "a=sendonly"), asked("04:00:02.350", "a=sendonly"), "", ""},
		{"ua-b told port 0", toldB(2350, "m=audio 4000 ", "m=audio 0 "), asked("04:00:02.350", "a=sendrecv, port 0"), "", ""},
		{"ua-b told to send to 0.0.0.0", toldB(2350, "c=IN IP4 10.89.0.1", "c=IN IP4 0.0.0.0"), asked("04:00:02.350", "a=sendrecv, c=0.0.0.0"), "", ""},
		{"ua-b told of no audio", toldB(2350, "m=audio ", "m=video "), asked("04:00:02.350", "no audio stream"), "", ""},
		{"ua-b told to send nothing, then a keepalive and a stray packet", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			u := r.Bridge[len(r.Bridge)-1]
			for _, b := range []string{"\r\n\r\n", "stray"} {
				u.At, u.Payload = u.At.Add(time.Millisecond), []byte(b)
				r.Bridge = append(r.Bridge, u)
			}
		}, asked("04:00:02.350", "a=inactive"), "", ""},
		{"ua-b stops sending after a keepalive", func(r *Run, c *call) {
			toldB(2350, "", "")(r, c)
			r.Bridge[len(r.Bridge)-1].Payload = []byte("\r\n\r\n")
		}, "", ownStop, ""},
		{"ua-b told in the gap to send nothing", toldB(2500, "a=sendrecv", "a=inactive"), asked("04:00:02.500", "a=inactive"), "", ""},
		{"ua-b told after the gap to send nothing", toldB(2710, "a=sendrecv", "a=inactive"), "", ownStop, ""},
		{"ua-b told to only send", toldB(2350, "a=sendrecv", "a=recvonly"), "", ownStop, ""},
		{"ua-b told to send nothing, then to send", func(r *Run, c *call) {
			toldB(2300, "a=sendrecv", "a=inactive")(r, c)
			r.Bridge = append(r.Bridge, sdpToB(r, c, t0.Add(2350*time.Millisecond), "", ""))
		}, "", ownStop, ""},
		{"ua-b told in the gap to send nothing, then to send", func(r *Run, c *call) {
			toldB(2400, "a=sendrecv", "a=inactive")(r, c)
			r.Bridge = append(r.Bridge, sdpToB(r, c, t0.Add(2500*time.Millisecond), "", ""))
		}, asked("04:00:02.400", "a=inactive"), "", ""},
		{"an SDP that cannot be read, then one that can", func(r *Run, c *call) {
			toldB(2300, "c=IN IP4 ", "c=IN IP6 ")(r, c)
			r.Bridge = append(r.Bridge, sdpToB(r, c, t0.Add(2350*time.Millisecond), "", ""))
		}, "", ownStop, ""},
		{"ua-b refused to send nothing", func(r *Run, c *call) {
			toldB(2300, "a=sendrecv", "a=sendonly")(r, c)
			r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-3, len(r.Bridge)-2)
			r.Bridge = append(r.Bridge, answerOf(r.Bridge[len(r.Bridge)-1], "488 Not Acceptable Here", "2 INVITE"))
		}, "", ownStop, ""},
		{"ua-b accepted to send nothing, among refusals of other requests", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=sendonly")(r, c)
			offer := r.Bridge[len(r.Bridge)-1]
			const no = "488 Not Acceptable Here"
			ofA, other := answerOf(offer, no, "2 INVITE"), answerOf(offer, no, "2 INVITE")
			ofA.Src = netip.AddrPort{}
			other.Payload = []byte(strings.Replace(string(other.Payload), "Call-ID: ", "Call-ID: other-", 1))
			r.Bridge = append(r.Bridge, answerOf(offer, "200 OK", "2 INVITE"), answerOf(offer, no, "1 INVITE"), answerOf(offer, no, "2 UPDATE"), ofA, other)
		}, asked("04:00:02.350", "a=sendonly"), "", ""},
		{"a 200 to ua-b that asks it to send nothing, and ua-b's refusal of an INVITE", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			last := r.Bridge[len(r.Bridge)-2:]
			r.Bridge = append(r.Bridge, answerOf(last[1], "488 Not Acceptable Here", "2 INVITE"))
			for i := range last {
				last[i].Payload = []byte(strings.Replace(string(last[i].Payload), "INVITE sip:ua-b SIP/2.0", "SIP/2.0 200 OK", 1))
			}
		}, strings.ReplaceAll(asked("04:00:02.350", "a=inactive"), "the INVITE", "the 200 to INVITE"), "", ""},
		{"ua-a asked ua-b to send nothing", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			i := len(r.Bridge) - 2
			r.Bridge[i] = fromA(r, r.Bridge[i], "a=sendrecv", "a=inactive")
		}, "", noted(", as ua-a asked: its INVITE that ua-b got at 04:00:02.350 has a=inactive"), ""},
		{"ua-b's offer changed on its way, and ua-a answered that", offerB("a=sendrecv", "a=recvonly"),
			"ua-b/relay-1/ua-a: in the bridge capture, no packet for 340ms from 04:00:02.361" + changed + "; ua-b/relay-1/ua-a: no packet for 340ms from 04:00:02.365" + changed, "", ""},
		{"ua-a answered ua-b's own offer with a stop", offerB("a=sendrecv", "a=sendrecv"), "", noted(answered), ""},
		{"the capture lacks ua-b's offer", offerB("", "a=recvonly"), "", noted(answered), ""},
		{"the capture lacks ua-b's offer as ua-a got it", offerB("a=recvonly", ""), "", noted(answered), ""},
		{"ua-b's offer was unreadable when it was sent", offerB("a=recvonly\r\nc=IN IP6 ::1", "a=sendrecv"), "", noted(answered), ""},
		{"ua-a asked, after an INVITE of ua-b with the same number that changed", func(r *Run, c *call) {
			offerB("a=sendrecv", "a=recvonly")(r, c)
			hold := sdpToB(r, c, t0.Add(2350*time.Millisecond), "a=sendrecv", "a=inactive")
			r.Bridge = append(r.Bridge[:len(r.Bridge)-2], answerOf(hold, "200 OK", "2 INVITE"), fromA(r, hold, "", ""), hold)
		}, "", noted(", as ua-a asked: its INVITE that ua-b got at 04:00:02.350 has a=inactive"), ""},
		{"ua-b's offer reached ua-a unreadable", offerB("a=sendrecv", "a=recvonly\r\nc=IN IP6 ::1"), "", noted(answered), ""},
		{"a planned hold", heldB(2350, 2690, "a=inactive"), "", "", ""},
		{"a planned hold that ua-b left 320 ms after the resume", heldB(2300, 2380, "a=inactive"), "", "ua-b/relay-1/ua-a: in the bridge capture, no packet for 321ms from 04:00:02.380, but ua-b sent the relay no packet for 340ms from 04:00:02.360; " +
			"ua-b/relay-1/ua-a: no packet for 325ms from 04:00:02.380, but ua-b sent the relay no packet for 340ms from 04:00:02.360", ""},
		{"a planned hold without a resume", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			r.Bridge = r.Bridge[:len(r.Bridge)-2]
		}, "", noted(asks), ""},
		{"a planned hold whose resume took 330 ms to ua-b", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			r.Bridge[len(r.Bridge)-2].At = t0.Add(2360 * time.Millisecond)
		}, "", "ua-b/relay-1/ua-a: ua-a sent ua-b a resume with a=sendrecv at 04:00:02.360, and ua-b got it at 04:00:02.690, 330ms later", ""},
		{"the same, and the relay did not send ua-b's last packet before the hold", func(r *Run, c *call) {
			lateB(r, c)
			drop(r, c, t0.Add(2360*time.Millisecond), t0.Add(2370*time.Millisecond))
		}, "", noWAV + "; " + tookLong, ""},
		{"the relay stops after a resume that took 320 ms", func(r *Run, c *call) {
			lateB(r, c)
			drop(r, c, t0.Add(2690*time.Millisecond), t0.Add(3010*time.Millisecond))
		}, "ua-b/relay-1/ua-a: in the bridge capture, no packet for 331ms from 04:00:02.690; ua-b/relay-1/ua-a: no packet for 335ms from 04:00:02.690, and packets of the bridge capture that ua-b sent the relay then: 17", noWAV + "; " + tookLong, ""},
		{"ua-b did not answer the resume and sent nothing again", func(r *Run, c *call) {
			neverB(r, c)
			r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-6, len(r.Bridge)-5)
		}, "", noWAV + "; " + unanswered, ""},
		{"the capture has no answer to the resume, and the relay stops", noAnswer, relayStops, noWAV + "; " + unanswered, ""},
		{"the same in a capture with a lost frame", func(r *Run, c *call) {
			noAnswer(r, c)
			r.BridgeStats.FragmentsDropped = 1
		}, "ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.705, and packets of the bridge capture that ua-b sent the relay then: 21", "ua-a/relay-1/ua-b: " + lostFragment + "; " + noWAV + "; " + unanswered + "; ua-b/relay-1/ua-a: in the bridge capture, no packet for 420ms from 04:00:02.701, but " + lostFragment + "; ua-b/relay-1/ua-a: " + lostFragment, ""},
		{"the same, and a second resume that ua-b accepted", func(r *Run, c *call) {
			noAnswer(r, c)
			next := sdpToB(r, c, t0.Add(3500*time.Millisecond), "CSeq: 2 ", "CSeq: 5 ")
			r.Bridge = append(r.Bridge, answerOf(next, "200 OK", "2 INVITE"), fromA(r, next, "", ""), next)
		}, relayStops, noWAV + "; " + unanswered, ""},
		{"the same, and a second planned hold", func(r *Run, c *call) {
			noAnswer(r, c)
			c.Holds = []uint32{2, 6}
			from, to := t0.Add(3500*time.Millisecond), t0.Add(4100*time.Millisecond)
			quietB(r, c, from, to)
			hold, next := sdpToB(r, c, from, "a=sendrecv", "a=inactive"), sdpToB(r, c, to, "CSeq: 2 ", "CSeq: 7 ")
			hold.Payload = bytes.Replace(hold.Payload, []byte("CSeq: 2 "), []byte("CSeq: 6 "), 1)
			r.Bridge = append(r.Bridge, answerOf(hold, "200 OK", "6 INVITE"), answerOf(next, "200 OK", "7 INVITE"), fromA(r, hold, "", ""), hold, fromA(r, next, "", ""), next)
		}, relayStops, noWAV + "; " + unanswered, ""},
		{"ua-b got a resume that is no SIP and sent nothing again", func(r *Run, c *call) {
			neverB(r, c)
			r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-6, len(r.Bridge)-5)
			got := &r.Bridge[len(r.Bridge)-1]
			got.Payload = bytes.Replace(got.Payload, []byte("Call-ID: "), []byte("Call-ID: x\r\nCall-ID: "), 1)
		}, "", noWAV + "; " + resumeAt + ", and ua-b got a message at 04:00:02.690 that cannot be read: sip: repeated Call-ID header", ""},
		{"ua-b accepted the resume and sent nothing again", neverB, "ua-b/relay-1/ua-a: in the bridge capture, no packet for 2.31s from 04:00:02.690; ua-b/relay-1/ua-a: no packet for 2.31s from 04:00:02.690, and the bridge capture does not show that ua-b stopped sending and went on", noWAV, ""},
		{"a planned hold whose first resume changed on its way", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			first := sdpToB(r, c, t0.Add(2356*time.Millisecond), "CSeq: 2 ", "CSeq: 3 ")
			got := first
			got.Payload = bytes.Replace(first.Payload, []byte("a=sendrecv"), []byte("a=inactive"), 1)
			r.Bridge = slices.Insert(r.Bridge, len(r.Bridge)-2, answerOf(first, "200 OK", "2 INVITE"), fromA(r, first, "", ""), got)
		}, "ua-b/relay-1/ua-a: ua-a sent ua-b a resume with a=sendrecv at 04:00:02.356, and ua-b got it with a=inactive; " + asked("04:00:02.356", "a=inactive"), "", ""},
		{"a planned hold that changed on its way", heldB(2350, 2690, "a=sendonly"), "", noted(asks), ""},
		{"a planned hold among other messages to ua-b", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			other := *c
			other.ID = "other"
			ack := sdpToB(r, c, t0.Add(2352*time.Millisecond), "INVITE sip", "ACK sip")
			head, _, _ := strings.Cut(string(ack.Payload), "Content-Type")
			ack.Payload = []byte(strings.Replace(head, "2 INVITE", "2 ACK", 1) + "\r\n")
			i := len(r.Bridge) - 2
			r.Bridge = slices.Insert(r.Bridge, i, ack, sdpToB(r, &other, t0.Add(2355*time.Millisecond), "CSeq: 2 ", "CSeq: 3 "))
		}, "", "", ""},
		{"a planned hold before the judged time", heldB(-9000, -8000, "a=inactive"), "", ownStop, ""},
		{"a planned hold that ua-b refused", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-5, len(r.Bridge)-4)
			r.Bridge = append(r.Bridge, answerOf(r.Bridge[len(r.Bridge)-3], "488 Not Acceptable Here", "2 INVITE"))
		}, "", ownStop, ""},
		{"a hold by an UPDATE with the planned number", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			for i := len(r.Bridge) - 5; i < len(r.Bridge)-2; i++ {
				r.Bridge[i].Payload = []byte(strings.ReplaceAll(string(r.Bridge[i].Payload), "INVITE", "UPDATE"))
			}
		}, "", noted(strings.ReplaceAll(asks, "INVITE", "UPDATE")), ""},
		{"the relay stops after a planned hold", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			drop(r, c, t0.Add(2690*time.Millisecond), t0.Add(3010*time.Millisecond))
		}, "ua-b/relay-1/ua-a: in the bridge capture, no packet for 331ms from 04:00:02.690; ua-b/relay-1/ua-a: no packet for 335ms from 04:00:02.690, and packets of the bridge capture that ua-b sent the relay then: 17", "ua-b/relay-1/ua-a: ua-a/out/recv.wav: missing", ""},
		{"the relay stops before a planned hold", func(r *Run, c *call) {
			heldB(2350, 2690, "a=inactive")(r, c)
			drop(r, c, t0.Add(2000*time.Millisecond), t0.Add(2350*time.Millisecond))
		}, "ua-b/relay-1/ua-a: in the bridge capture, no packet for 369ms from 04:00:01.981; ua-b/relay-1/ua-a: no packet for 365ms from 04:00:01.985, and packets of the bridge capture that ua-b sent the relay then: 18", "ua-b/relay-1/ua-a: ua-a/out/recv.wav: missing", ""},
		{"the same among other messages of ua-a", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			i := len(r.Bridge) - 2
			offer := r.Bridge[i]
			r.Bridge[i] = fromA(r, offer, "a=sendrecv", "a=inactive")
			later := fromA(r, offer, "", "")
			later.At = later.At.Add(time.Millisecond)
			r.Bridge = append(r.Bridge, later, fromA(r, offer, "Call-ID: ", "Call-ID: other-"), fromA(r, offer, "CSeq: 2 INVITE", "CSeq: 2 UPDATE"),
				fromA(r, offer, "INVITE sip:ua-b SIP/2.0", "SIP/2.0 200 OK"))
		}, "", noted(", as ua-a asked: its INVITE that ua-b got at 04:00:02.350 has a=inactive"), ""},
		{"the capture lacks the INVITE as ua-a sent it", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-2, len(r.Bridge)-1)
		}, strings.ReplaceAll(asked("04:00:02.350", "a=inactive"), "sent a=sendrecv", "sent none in the capture, which is whole from 12:55:52.613 to 04:00:06.301"), "", ""},
		{"the same, but the capture has a message of ua-a that is no SIP", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			sent := &r.Bridge[len(r.Bridge)-2]
			sent.Payload = bytes.Replace(sent.Payload, []byte("Call-ID: "), []byte("Call-ID: x\r\nCall-ID: "), 1)
		}, "", noted(", as the INVITE at 04:00:02.350 asked with a=inactive, and the capture lacks it as ua-a sent it, but has a message at 04:00:02.350 that cannot be read: sip: repeated Call-ID header"), ""},
		{"the same, but the capture has a later message of ua-a that is no SIP", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			sent := &r.Bridge[len(r.Bridge)-2]
			sent.At, sent.Payload = sent.At.Add(time.Second), []byte("stray")
		}, strings.ReplaceAll(asked("04:00:02.350", "a=inactive"), "sent a=sendrecv", "sent none in the capture, which is whole from 12:55:52.613 to 04:00:06.301"), "", ""},
		{"the same in a capture from after the first INVITE", func(r *Run, c *call) {
			invite := func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("INVITE ")) }
			first := r.Bridge[slices.IndexFunc(r.Bridge, invite)]
			r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), invite)
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-2, len(r.Bridge)-1)
			relayed := first
			relayed.Src = netip.AddrPort{}
			r.Bridge = append(r.Bridge, relayed, fromA(r, first, "Call-ID: ", "Call-ID: other-"))
			for _, ed := range [][2]string{{"INVITE", "OPTIONS"}, {"\r\nTo: ", "\r\nTo: <sip:ua-b>;tag=b\r\nX: "}} {
				u := fromA(r, first, "", "")
				u.Payload = bytes.ReplaceAll(u.Payload, []byte(ed[0]), []byte(ed[1]))
				r.Bridge = append(r.Bridge, u)
			}
		}, "", noted(", as the INVITE at 04:00:02.350 asked with a=inactive, and the capture lacks it as ua-a sent it"), ""},
		{"ua-b told to send nothing, and accepted only others", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			offer := r.Bridge[len(r.Bridge)-1]
			r.Bridge = slices.Delete(r.Bridge, len(r.Bridge)-3, len(r.Bridge)-2)
			ofA, other := answerOf(offer, "200 OK", "2 INVITE"), answerOf(offer, "200 OK", "2 INVITE")
			ofA.Src = netip.AddrPort{}
			other.Payload = []byte(strings.Replace(string(other.Payload), "Call-ID: ", "Call-ID: other-", 1))
			r.Bridge = append(r.Bridge, answerOf(offer, "200 OK", "1 INVITE"), answerOf(offer, "200 OK", "2 UPDATE"), ofA, other)
		}, "", ownStop, ""},
		{"an INVITE to ua-b that lost its SDP", toldB(2350, "Content-Type: application/sdp", "Content-Type: text/plain"), asked("04:00:02.350", "no SDP"), "", ""},
		{"ua-a sent an INVITE without an SDP", func(r *Run, c *call) {
			toldB(2350, "Content-Type: application/sdp", "Content-Type: text/plain")(r, c)
			i := len(r.Bridge) - 2
			r.Bridge[i] = fromA(r, r.Bridge[i+1], "", "")
		}, "", noted(", as ua-a asked: its INVITE that ua-b got at 04:00:02.350 has no SDP"), ""},
		{"ua-a's INVITE cannot be read", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			i := len(r.Bridge) - 2
			r.Bridge[i] = fromA(r, r.Bridge[i], "c=IN IP4 ", "c=IN IP6 ")
		}, "", noted(`, as the INVITE at 04:00:02.350 asked with a=inactive, and as ua-a sent it, it cannot be read: sdp: unsupported address type "IP6", IPv4 only`), ""},
		{"a 200 to ua-b that lost its SDP", answerB("\r\nContent-Type: application/sdp\r\n\r\nv=0\r\nc=IN IP4 10.89.0.1\r\nm=audio 4000 RTP/AVP 0\r\n"),
			strings.ReplaceAll(asked("04:00:02.350", "no SDP"), "the INVITE", "the 200 to INVITE"), "", ""},
		{"ua-a sent a 200 without an SDP", answerB(""), "", noted(", as ua-a asked: its 200 to INVITE that ua-b got at 04:00:02.350 has no SDP"), ""},
		{"ua-b told to send nothing, then an ACK", func(r *Run, c *call) {
			toldB(2350, "a=sendrecv", "a=inactive")(r, c)
			u := sdpToB(r, c, t0.Add(2352*time.Millisecond), "INVITE sip", "ACK sip")
			head, _, _ := strings.Cut(string(u.Payload), "Content-Type")
			u.Payload = []byte(strings.Replace(head, "2 INVITE", "2 ACK", 1) + "\r\n")
			r.Bridge = append(r.Bridge, u)
		}, asked("04:00:02.350", "a=inactive"), "", ""},
		{"an INFO to ua-b without an SDP", func(r *Run, c *call) {
			toldB(2350, "Content-Type: application/sdp", "Content-Type: text/plain")(r, c)
			u := &r.Bridge[len(r.Bridge)-1]
			head, _, _ := strings.Cut(string(u.Payload), "v=0")
			u.Payload = []byte(strings.ReplaceAll(head, "INVITE", "INFO") + "hello")
		}, "", ownStop, ""},
		{"a 200 to OPTIONS of ua-b", func(r *Run, c *call) {
			answerB("")(r, c)
			for i := len(r.Bridge) - 2; i < len(r.Bridge); i++ {
				r.Bridge[i].Payload = []byte(strings.Replace(string(r.Bridge[i].Payload), "2 INVITE", "2 OPTIONS", 1))
			}
		}, "", ownStop, ""},
		{"a 488 to ua-b with port 0", func(r *Run, c *call) {
			toldB(2350, "INVITE sip:ua-b SIP/2.0", "SIP/2.0 488 Not Acceptable Here")(r, c)
			u := &r.Bridge[len(r.Bridge)-1]
			u.Payload = []byte(strings.Replace(string(u.Payload), "m=audio 4000", "m=audio 0", 1))
		}, "", ownStop, ""},
		{"another call to ua-b that asks for nothing", func(r *Run, c *call) {
			stopB(r, c)
			other := *c
			other.ID = "other"
			r.Bridge = append(r.Bridge, sdpToB(r, &other, t0.Add(2350*time.Millisecond), "a=sendrecv", "a=inactive"))
		}, "", ownStop, ""},
		{"an SDP to ua-b that cannot be read", toldB(2350, "c=IN IP4 ", "c=IN IP6 "), "", noted(`, and the INVITE it got at 04:00:02.350 cannot be read: sdp: unsupported address type "IP6", IPv4 only`), ""},
		{"packets read late, then the relay stops", func(r *Run, c *call) {
			at := r.A.In[115].At.Add(50 * time.Millisecond)
			for i := 100; i < 116; i++ {
				r.A.In[i].At = at
			}
			from, to := r.B.Out[r.A.In[116].Seq-r.B.Out[0].Seq].At, r.A.In[132].At.Add(-10*time.Millisecond)
			r.A.In = slices.Delete(r.A.In, 116, 132)
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool {
				return u.Dst == c.Legs.Caller.RTP && u.At.After(from) && u.At.Before(to)
			})
			r.A.WAV, r.Unread = nil, map[string]string{"ua-a/out/recv.wav": "missing"}
		}, "ua-b/relay-1/ua-a: in the bridge capture, no packet for 340ms from 04:00:02.361",
			"ua-b/relay-1/ua-a: ua-a/out/recv.wav: missing; ua-b/relay-1/ua-a: no packet for 370ms from 04:00:02.045, but at most 20ms without one in the bridge capture, 350ms less: the UA read them late",
			"ua-b/relay-1/ua-a: from the UA's log to its peer's, packet 103 of SSRC 8 took 355ms, want 0 to 20.8735ms within 1ms"},
		{"packets the relay held back", func(r *Run, c *call) {
			at := r.A.In[120].At
			for i := 100; i < 120; i++ {
				r.A.In[i].At = at
			}
			for i, u := range r.Bridge {
				if u.Dst == c.Legs.Caller.RTP && u.At.After(r.A.In[99].At) && u.At.Before(at) {
					r.Bridge[i].At = at.Add(-time.Millisecond)
				}
			}
			slices.SortStableFunc(r.Bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		}, "ua-b/relay-1/ua-a: in the bridge capture, no packet for 423ms from 04:00:02.041; ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.045, and packets of the bridge capture that ua-b sent the relay then: 21; " +
			"ua-b/relay-1/ua-a: the relay took up to 404ms between the bridge capture's points, want at most 20.8735ms", "",
			"ua-b/relay-1/ua-a: from the UA's log to its peer's, packet 103 of SSRC 8 took 405ms, want 0 to 20.8735ms within 1ms"},
		{"a payload", func(r *Run, _ *call) { r.A.In[60].Sum = "x" },
			"ua-b/relay-1/ua-a: packet 63 of SSRC 8 arrived with payload type 0 and payload x, sent with 0 and 63", "", ""},
		{"another SSRC", func(r *Run, _ *call) {
			for i := range r.B.In {
				r.B.In[i].SSRC = 9
			}
		}, "ua-a/relay-1/ua-b: packet 50 of SSRC 9, timestamp 8000, was never sent; " +
			"ua-a/relay-1/ua-b: the first packet received is not one the peer sent", "", "ua-a/relay-1/ua-b: from the UA's log to its peer's, no packet received was sent"},
		{"crosstalk", func(r *Run, _ *call) {
			for _, p := range slices.Clone(r.B.In) {
				r.B.In = append(r.B.In, Packet{At: p.At.Add(10 * time.Millisecond), SSRC: 9, Seq: p.Seq, TS: p.TS, Sum: "c"})
			}
			slices.SortFunc(r.B.In, func(a, b Packet) int { return a.At.Compare(b.At) })
		}, "ua-a/relay-1/ua-b: packet 50 of SSRC 9, timestamp 8000, was never sent", "", ""},
		{"echo", func(r *Run, _ *call) {
			r.B.In, r.B.WAV = r.A.In, r.A.WAV
		}, "ua-a/relay-1/ua-b: packet 50 of SSRC 8, timestamp 8000, was never sent; " +
			"ua-a/relay-1/ua-b: the first packet received is not one the peer sent", "", "ua-a/relay-1/ua-b: from the UA's log to its peer's, no packet received was sent"},
		{"the relay stops, then foreign media", func(r *Run, c *call) {
			stop := t0.Add(2 * time.Second)
			for i, p := range r.B.In {
				if p.At.After(stop) {
					r.B.In[i].SSRC = 9
				}
			}
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.Callee.RTP && u.At.After(stop) })
		}, "ua-a/relay-1/ua-b: packet 100 of SSRC 9, timestamp 16000, was never sent", "ua-a/relay-1/ua-b: in the bridge capture, no packet for 3.019s from 04:00:01.981, but the UA logged packets there that the capture lacks", ""},
		{"ua-a's log ends before the window", func(r *Run, _ *call) { r.A.Out = r.A.Out[:40] }, "", "ua-a/relay-1/ua-b: ua-a/out/rtp-out.tsv ends at 04:00:00.780, and the bridge capture has a packet at 04:00:01.100", ""},
		{"ua-b's log ends before the window", func(r *Run, _ *call) { r.B.In = r.B.In[:30] }, "", "ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv ends at 04:00:00.645, and the bridge capture has a packet at 04:00:00.961", ""},
		{"nothing logged", func(r *Run, _ *call) { r.A.Out, r.B.In = nil, nil }, "",
			"ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv is empty, and the bridge capture has a packet at 04:00:01.321; " +
				"ua-a/relay-1/ua-b: ua-a/out/rtp-out.tsv is empty, and the bridge capture has a packet at 04:00:01.320", ""},
		{"nothing sent or received", func(r *Run, c *call) {
			r.A.Out, r.B.In = nil, nil
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.RelayForCaller.RTP || u.Dst == c.Legs.Callee.RTP })
		}, "ua-a/relay-1/ua-b: in the bridge capture, no packet for 4s from 04:00:01.000; ua-a/relay-1/ua-b: no packet for 4s from 04:00:01.000, and the bridge capture does not show that ua-a stopped sending and went on",
			"ua-a/relay-1/ua-b: the bridge capture shows no packet both sent to the relay and relayed; ua-a/relay-1/ua-b: the sender logged no packet in the window", ""},
		{"ua-b's log cut in the window", func(r *Run, _ *call) { r.B.In = r.B.In[:100] }, "",
			"ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv ends at 04:00:02.045, and the bridge capture has a packet at 04:00:02.361", ""},
		{"that and a gap before", func(r *Run, _ *call) { r.B.In = slices.Delete(r.B.In[:100], 60, 80) },
			"ua-a/relay-1/ua-b: no packet for 420ms from 04:00:01.245, and packets of the bridge capture there that its log lacks: 20",
			"ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv ends at 04:00:02.045, and the bridge capture has a packet at 04:00:02.361", ""},
		{"ua-a's log cut in the window", func(r *Run, _ *call) { r.A.Out = r.A.Out[:100] }, "",
			"ua-a/relay-1/ua-b: ua-a/out/rtp-out.tsv ends at 04:00:01.980, and the bridge capture has a packet at 04:00:02.300", ""},
		{"the same, and a packet never sent before the cut", func(r *Run, _ *call) { r.A.Out, r.B.In[60].SSRC = r.A.Out[:100], 9 },
			"ua-a/relay-1/ua-b: packet 63 of SSRC 9, timestamp 10080, was never sent",
			"ua-a/relay-1/ua-b: ua-a/out/rtp-out.tsv ends at 04:00:01.980, and the bridge capture has a packet at 04:00:02.300", ""},
		{"the same, after the cut", func(r *Run, _ *call) { r.A.Out, r.B.In[110].SSRC = r.A.Out[:100], 9 }, "",
			"ua-a/relay-1/ua-b: ua-a/out/rtp-out.tsv ends at 04:00:01.980, and the bridge capture has a packet at 04:00:02.300", ""},
		{"ua-b killed, no relayed packet captured after", func(r *Run, c *call) {
			r.B.In, r.B.Exit = r.B.In[:100], "137"
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.Callee.RTP && u.At.After(r.B.In[99].At) })
		}, "ua-a/relay-1/ua-b: in the bridge capture, no packet for 2.959s from 04:00:02.041", `ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv ends at 04:00:02.045, and sipua exited with "137"`, ""},
		{"the same, ua-b exited with 1", func(r *Run, c *call) {
			r.B.In, r.B.Exit = r.B.In[:100], "1"
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.Callee.RTP && u.At.After(r.B.In[99].At) })
		}, "ua-a/relay-1/ua-b: in the bridge capture, no packet for 2.959s from 04:00:02.041; ua-a/relay-1/ua-b: no packet for 2.955s from 04:00:02.045, and packets of the bridge capture that ua-a sent the relay then: 147", "", ""},
		{"the same, no capture", func(r *Run, _ *call) {
			r.B.In, r.B.Exit = r.B.In[:100], "1"
			r.Bridge, r.BridgeStats.IncompleteTail = nil, true
		}, "", `ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv ends at 04:00:02.045, and sipua exited with "1"; ` +
			"ua-a/relay-1/ua-b: in the bridge capture, no packet for 4s from 04:00:01.000, but the bridge capture ends inside a record; ua-a/relay-1/ua-b: the bridge capture ends inside a record; ua-b/relay-1/ua-a: in the bridge capture, no packet for 4s from 04:00:01.000, but the bridge capture ends inside a record; ua-b/relay-1/ua-a: the bridge capture ends inside a record", ""},
		{"ua-b killed after the window", func(r *Run, _ *call) { r.B.In, r.B.Exit = r.B.In[:260], "137" }, "", "", ""},
		{"no log and a late relayed packet", func(r *Run, c *call) {
			relayLate(r, c, 100, 21*time.Millisecond)
			r.A.Out = nil
		}, "ua-a/relay-1/ua-b: the relay took up to 21ms between the bridge capture's points, want at most 17.776ms",
			"ua-a/relay-1/ua-b: ua-a/out/rtp-out.tsv is empty, and the bridge capture has a packet at 04:00:01.320", ""},
		{"one stray packet", func(r *Run, _ *call) {
			r.B.In = []Packet{{At: t0.Add(1100 * time.Millisecond), SSRC: 9, Seq: 1, TS: 160, Sum: "1"}}
		}, "ua-a/relay-1/ua-b: packet 1 of SSRC 9, timestamp 160, was never sent",
			"ua-a/relay-1/ua-b: ua-b/out/rtp-in.tsv ends at 04:00:01.100, and the bridge capture has a packet at 04:00:01.421", ""},
		{"the relay stops sending to ua-b", func(r *Run, c *call) {
			stop := t0.Add(500 * time.Millisecond)
			r.B.In = slices.DeleteFunc(r.B.In, func(p Packet) bool { return p.At.After(stop) })
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == c.Legs.Callee.RTP && u.At.After(stop) })
		}, "ua-a/relay-1/ua-b: in the bridge capture, no packet for 4s from 04:00:01.000; ua-a/relay-1/ua-b: no packet for 4s from 04:00:01.000, and packets of the bridge capture that ua-a sent the relay then: 199",
			"ua-a/relay-1/ua-b: the bridge capture shows no packet both sent to the relay and relayed",
			"ua-a/relay-1/ua-b: from the UA's log to its peer's, no packet received was sent"},
		{"no transit bound", func(r *Run, _ *call) {
			r.Batch.DDirMs = maps.Clone(r.Batch.DDirMs)
			delete(r.Batch.DDirMs, "ua-b/relay-1/ua-a")
		}, "", "the oracle has no transit bound for ua-b/relay-1/ua-a", ""},
		{"a gap and no transit bound", func(r *Run, _ *call) {
			r.Batch.DDirMs = maps.Clone(r.Batch.DDirMs)
			delete(r.Batch.DDirMs, "ua-b/relay-1/ua-a")
			r.A.In = slices.Delete(r.A.In, 100, 120)
		}, "ua-b/relay-1/ua-a: no packet for 420ms from 04:00:02.045, and packets of the bridge capture there that its log lacks: 20", "the oracle has no transit bound for ua-b/relay-1/ua-a", ""},
		{"crosstalk and no transit bound", func(r *Run, _ *call) {
			r.Batch.DDirMs = maps.Clone(r.Batch.DDirMs)
			delete(r.Batch.DDirMs, "ua-a/relay-1/ua-b")
			for _, p := range slices.Clone(r.B.In) {
				r.B.In = append(r.B.In, Packet{At: p.At.Add(10 * time.Millisecond), SSRC: 9, Seq: p.Seq, TS: p.TS, Sum: "c"})
			}
			slices.SortFunc(r.B.In, func(a, b Packet) int { return a.At.Compare(b.At) })
		}, "ua-a/relay-1/ua-b: packet 50 of SSRC 9, timestamp 8000, was never sent", "the oracle has no transit bound for ua-a/relay-1/ua-b", ""},
		{"a payload and no transit bound", func(r *Run, _ *call) {
			r.Batch.DDirMs = maps.Clone(r.Batch.DDirMs)
			delete(r.Batch.DDirMs, "ua-b/relay-1/ua-a")
			r.A.In[60].Sum = "x"
		}, "ua-b/relay-1/ua-a: packet 63 of SSRC 8 arrived with payload type 0 and payload x, sent with 0 and 63",
			"the oracle has no transit bound for ua-b/relay-1/ua-a", ""},
		{"an empty oracle batch and a payload", func(r *Run, _ *call) {
			r.Batch = oracle.Batch{}
			r.A.In[60].Sum = "x"
		}, "ua-b/relay-1/ua-a: packet 63 of SSRC 8 arrived with payload type 0 and payload x, sent with 0 and 63",
			"the oracle has no transit bound for ua-a/relay-1/ua-b; the oracle has no transit bound for ua-b/relay-1/ua-a", ""},
		{"a capture judgment", func(_ *Run, c *call) {
			c.Captured = slices.Clone(c.Captured)
			c.Captured[2].Result, c.Captured[2].Reasons = judge.Fail, []string{"content/packets: a datagram from ua-a to ua-b"}
		}, "content/packets: a datagram from ua-a to ua-b", "", ""},
		{"a void capture judgment", func(_ *Run, c *call) {
			c.Captured = slices.Clone(c.Captured)
			c.Captured[0].Result, c.Captured[0].Reasons = judge.Void, []string{"observation-requirement/sdp: no a=rtcp"}
		}, "", "observation-requirement/sdp: no a=rtcp", ""},
		{"a UA's SDP without a=rtcp", func(_ *Run, c *call) {
			c.Captured = append(slices.Clone(c.Captured), judge.Judgment{Kind: judge.RTCP, Result: judge.Void,
				Reasons: []string{"observation-requirement/rtcp-attr: the SDP of the leg relay to caller has no a=rtcp"}},
				judge.Judgment{Kind: judge.RTCP, Result: judge.Fail, Reasons: []string{"content/rtcp: no RTCP"}})
		}, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, c := r, c // each case edits its own copies
			r.Clock = time.Millisecond
			scripted(&r, t0, 6)
			bridged(&r, c.Legs)
			tc.edit(&r, &c)
			w := window{t0.Add(time.Second), t0.Add(5 * time.Second)}
			fails, voids, notes := r.media(c, windows{w, w, w})
			got, void, note := strings.Join(fails, "; "), strings.Join(voids, "; "), strings.Join(notes, "; ")
			if got != tc.fails || void != tc.void || note != tc.notes {
				t.Errorf("got %q, void %q, notes %q; want %q, void %q, notes %q", got, void, note, tc.fails, tc.void, tc.notes)
			}
		})
	}
}

func TestKept(t *testing.T) {
	r, c := m01Run(t)
	c.Keys = map[string]string{"dra-claim-uid": "claim-1", "dra-relay-epoch": "ep-1"}
	re := func(claim, epoch string) v1alpha1.RelayEpoch {
		var re v1alpha1.RelayEpoch
		re.Name, re.Spec.Block, re.Spec.ClaimUID, re.Spec.Epoch = "relay-1", "block-1", claim, epoch
		return re
	}
	q := func(block string) v1alpha1.BlockQuarantine {
		var q v1alpha1.BlockQuarantine
		q.Name, q.Spec.Block, q.Spec.Reason = "q-1", block, "UnplannedEnd"
		return q
	}
	for _, tc := range []struct {
		name        string
		epochs      []v1alpha1.RelayEpoch
		quarantines []v1alpha1.BlockQuarantine
		want        string
	}{
		{"kept", []v1alpha1.RelayEpoch{re("claim-2", "ep-2"), re("claim-1", "ep-1")}, []v1alpha1.BlockQuarantine{q("block-2")}, ""},
		{"a new epoch", []v1alpha1.RelayEpoch{re("claim-1", "ep-2")}, nil, "no RelayEpoch has Claim UID claim-1 and epoch ep-1 at the end"},
		{"a new claim", []v1alpha1.RelayEpoch{re("claim-2", "ep-1")}, nil, "no RelayEpoch has Claim UID claim-1 and epoch ep-1 at the end"},
		{"quarantined", []v1alpha1.RelayEpoch{re("claim-1", "ep-1")}, []v1alpha1.BlockQuarantine{q("block-1")},
			"BlockQuarantine q-1 holds block block-1 for UnplannedEnd"},
	} {
		r.Epochs, r.Quarantines = tc.epochs, tc.quarantines
		fails, voids := r.kept(c)
		if got := strings.Join(fails, "; "); got != tc.want || voids != nil {
			t.Errorf("%s: got %q, void %q; want %q", tc.name, got, voids, tc.want)
		}
	}
	// r's block is quarantined still.
	r.Unread = map[string]string{"blockquarantines.json": "cut"}
	if fails, voids := r.kept(c); len(fails) != 1 || !slices.Equal(voids, []string{"blockquarantines.json: cut"}) {
		t.Errorf("blockquarantines.json cut: got %q, void %q; want the quarantine and the file", fails, voids)
	}
	r.Unread, r.Epochs = map[string]string{"relayepochs.json": "cut"}, nil
	quarantined := r
	quarantined.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Epochs: []string{c.Keys["dra-relay-epoch"]}}}}
	if fails, _ := quarantined.kept(c); len(fails) != 1 {
		t.Errorf("relayepochs.json cut and a quarantine of the epoch: got %q, want it", fails)
	}
	if fails, voids := r.kept(c); fails != nil || !slices.Equal(voids, []string{"relayepochs.json: cut"}) {
		t.Errorf("relayepochs.json cut: got %q, void %q; want only the file", fails, voids)
	}
}
