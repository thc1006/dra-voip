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
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// ua-a's rtp-out.tsv and ua-b's rtp-in.tsv of six packets whose sequence
// numbers and timestamps wrap.
func fixture(t *testing.T) (out, in []Packet) {
	t.Helper()
	out, err := ReadPackets(filepath.Join("testdata", "media", "rtp-out.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	in, err = ReadPackets(filepath.Join("testdata", "media", "rtp-in.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	return out, in
}

func TestReadPackets(t *testing.T) {
	out, in := fixture(t)
	want := Packet{
		At:   time.Date(2026, 12, 19, 4, 0, 0, 23959000, time.UTC),
		From: netip.MustParseAddrPort("10.77.0.31:30002"),
		To:   netip.MustParseAddrPort("10.77.0.22:4000"),
		SSRC: 2864434397,
		Seq:  65535,
		Sum:  "e1dbadd789b6721b7b73ce1429d0733f0909163d7aaf56e898919c0cf563fa52",
	}
	if len(out) != 6 || len(in) != 6 || in[1] != want || !in[0].Marker || in[2].TS != 160 {
		t.Errorf("got %d and %d packets, the second received %+v; want 6, 6 and %+v", len(out), len(in), in[1], want)
	}
}

// TestReadCut reads logs with a broken line and a last one cut short.
func TestReadCut(t *testing.T) {
	for _, name := range []string{"media/rtp-in.tsv", "m13/ua-a/sip.log"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitAfter(strings.TrimSuffix(string(b), "\n"), "\n")
		lines[1] = "broken\n"
		path := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o644); err != nil {
			t.Fatal(err)
		}
		var n int
		if strings.HasSuffix(name, ".tsv") {
			var ps []Packet
			ps, err = ReadPackets(path)
			n = len(ps)
		} else {
			var ls []SIPLine
			ls, err = ReadSIPLog(path)
			n = len(ls)
		}
		if want := len(lines) - 2; n != want || err == nil || !strings.Contains(err.Error(), "line 2: ") || !strings.Contains(err.Error(), "is cut short") {
			t.Errorf("%s: read %d lines, error %v; want %d, and lines 2 and %d named", name, n, err, want, len(lines))
		}
	}
}

// TestGaps has packets of a kind run of M13 to ua-a: ua-b sent none for
// 220 ms, and ua-a then read the next one 84 ms late.
func TestGaps(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "media", "late-read.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	dst := netip.MustParseAddrPort("10.89.0.221:4000")
	var in []Packet
	var bridge []capture.UDP
	for l := range strings.Lines(string(b)) {
		var at, read string
		var p Packet
		if _, err := fmt.Sscan(l, &at, &read, &p.SSRC, &p.Seq, &p.TS); err != nil {
			t.Fatal(err)
		}
		sent, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			t.Fatal(err)
		}
		if p.At, err = time.Parse(time.RFC3339Nano, read); err != nil {
			t.Fatal(err)
		}
		in = append(in, p)
		bridge = append(bridge, capture.UDP{At: sent, Dst: dst, Payload: rtpHeader(p)})
	}
	first := slices.IndexFunc(in, func(p Packet) bool { return p.Seq == 35827 })
	// waited has the relay send the packets after the stall d after those before.
	waited := func(d time.Duration) []capture.UDP {
		c := slices.Clone(bridge)
		late := c[first-1].At.Add(d).Sub(c[first].At)
		for i := first; i < len(c); i++ {
			c[i].At = c[i].At.Add(late)
		}
		return c
	}
	// stopped has the relay stop for 320 ms after the packet read late. That
	// is under 300 ms in the UA's log, which has the packet 84 ms late.
	stopped, inStopped := slices.Clone(bridge), slices.Clone(in)
	for i := first + 1; i < len(in); i++ {
		stopped[i].At = bridge[i].At.Add(320 * time.Millisecond)
		inStopped[i].At = stopped[i].At.Add(100 * time.Microsecond)
	}
	// resent has the relay send the packets of order, the last of them 400 ms
	// after the one before, between those before the first and the later ones.
	resent := func(order ...int) (in2 []Packet, sent2 []capture.UDP) {
		at := bridge[order[0]].At
		add := func(i int, at time.Time) {
			p, u := in[i], bridge[i]
			p.At, u.At = at.Add(100*time.Microsecond), at
			in2, sent2 = append(in2, p), append(sent2, u)
		}
		for i := range order[0] {
			add(i, bridge[i].At)
		}
		for k, i := range order {
			if k == len(order)-1 {
				at = at.Add(400 * time.Millisecond)
			}
			add(i, at)
			at = at.Add(time.Millisecond)
		}
		for i := first; i < len(in); i++ {
			add(i, at.Add(bridge[i].At.Sub(bridge[first].At)))
		}
		return in2, sent2
	}
	inLast, sentLast := resent(first-1, first-1)
	inTwo, sentTwo := resent(first-2, first-1, first-2, first-1)
	prompt := slices.Clone(in)
	for i := range prompt {
		prompt[i].At = bridge[i].At
	}
	// relayed adds what ua-b sent the relay, each packet 1 ms before the
	// relay sent it on, and then has the relay send those from first on
	// another hold later.
	dst2 := netip.MustParseAddrPort("10.89.0.223:30000")
	relayed := func(down []capture.UDP, hold time.Duration) []capture.UDP {
		var c []capture.UDP
		for i, u := range down {
			up := u
			up.At, up.Dst = u.At.Add(-time.Millisecond), dst2
			if i >= first {
				u.At = u.At.Add(hold)
			}
			c = append(c, up, u)
		}
		return c
	}
	paused := waited(320 * time.Millisecond)
	// read has the UA log each packet of the capture 0.1 ms after the relay
	// sent it.
	read := func(c []capture.UDP) (ps []Packet) {
		for _, p := range (Way{Bridge: c}).packets(dst) {
			p.At = p.At.Add(100 * time.Microsecond)
			ps = append(ps, p)
		}
		return ps
	}
	sentOn, inPaused := relayed(paused, 0), read(paused)
	heldOn := relayed(paused, 200*time.Millisecond)
	// unsent lacks what the relay sent of the packets from i to j.
	unsent := func(c []capture.UDP, i, j int) []capture.UDP {
		c = slices.Clone(c)
		for k := j - 1; k >= i; k-- {
			c = slices.Delete(c, 2*k+1, 2*k+2)
		}
		return c
	}
	// sentUp is sentOn with only those of ua-b's packets that keep accepts.
	sentUp := func(keep func(at time.Time) bool) []capture.UDP {
		return slices.DeleteFunc(slices.Clone(sentOn), func(u capture.UDP) bool { return u.Dst == dst2 && !keep(u.At) })
	}
	flowing, ended := relayed(bridge, 0), relayed(bridge[:first], 0)
	dropped, oneDropped := unsent(flowing, first+1, first+26), unsent(sentOn, first, first+1)
	// In astray, ua-b sent the packets that the relay did not send on to
	// another port.
	astray := slices.Clone(dropped)
	for i, u := range astray {
		if u.Dst == dst2 && !slices.ContainsFunc(astray, func(v capture.UDP) bool { return v.Dst == dst && bytes.Equal(v.Payload, u.Payload) }) {
			astray[i].Dst = netip.AddrPortFrom(dst2.Addr(), dst2.Port()+2)
		}
	}
	without := func(i int) []capture.UDP { return slices.Delete(slices.Clone(bridge), i, i+1) }
	extra := in[first]
	extra.Seq--
	extra.TS++
	const (
		gap     = "no packet for 303.955431ms from 10:24:19.270"
		unshown = ", and the bridge capture does not show that ua-b stopped sending and went on"
		unknown = ", and whether ua-b stopped sending is not known: dropped"
		sending = ", and packets of the bridge capture that ua-b sent the relay then: "
	)
	for _, c := range []struct {
		name        string
		in          []Packet
		bridge      []capture.UDP
		lost        string
		dst         netip.AddrPort
		fails, void string
	}{
		{"read late", in, bridge, "", dst, "", gap + ", but at most 219.855ms without one in the bridge capture, 84.100431ms less: the UA read them late"},
		{"300 ms in the capture too", in, waited(MaxGap), "", dst, "", gap + ", but at most 300ms without one in the bridge capture, 3.955431ms less: the UA read them late"},
		{"more than 300 ms in the capture too", in, waited(MaxGap + time.Microsecond), "", dst, gap + unshown, ""},
		{"304 ms in the capture too", in, waited(304 * time.Millisecond), "", dst, gap + unshown, ""},
		{"the relay stops after the late packet", inStopped, stopped, "", dst, "",
			gap + ", but at most 219.855ms without one in the bridge capture, 84.100431ms less: the UA read them late"},
		{"the relay stops, then sends the last packet again", inLast, sentLast, "", dst, "no packet for 401ms from 10:24:19.271" + unshown, ""},
		{"the relay stops, then sends one of two resent packets", inTwo, sentTwo, "", dst, "no packet for 401ms from 10:24:19.258" + unshown, ""},
		{"a capture that lost a frame", in, bridge, "dropped", dst, gap + unknown, ""},
		{"a packet that the UA did not log", in, slices.Insert(slices.Clone(bridge), first, capture.UDP{At: bridge[first].At, Dst: dst, Payload: rtpHeader(extra)}), "", dst,
			gap + ", and packets of the bridge capture there that its log lacks: 1", ""},
		{"no packet before the gap captured", in, without(first - 1), "", dst, gap + unshown, ""},
		{"no packet after the gap captured", in, without(first), "", dst, gap + unshown, ""},
		{"none logged before the gap", in[first:], bridge, "", dst, "no packet for 663.791433ms from 10:24:18.911" + unshown, ""},
		{"none logged after the gap", in[:first], bridge, "", dst, "no packet for 719.595757ms from 10:24:19.270" + unshown, ""},
		{"no capture", in, nil, "", dst, gap + unshown, ""},
		{"packets to another UA", in, bridge, "", netip.MustParseAddrPort("10.89.0.222:4000"), gap + unshown, ""},
		{"ua-b stops", inPaused, sentOn, "", dst, "", "no packet for 320ms from 10:24:19.271, but ua-b sent the relay no packet for 320ms from 10:24:19.269"},
		{"ua-b stops, in a capture that lost a frame", inPaused, sentOn, "dropped", dst, "no packet for 320ms from 10:24:19.271" + unknown, ""},
		{"ua-b stops, the capture lacks what it sent", inPaused, paused, "", dst, "no packet for 320ms from 10:24:19.271" + unshown, ""},
		{"ua-b stops, the capture lacks what it sent before", inPaused, sentUp(func(at time.Time) bool { return at.After(paused[first-1].At) }), "", dst,
			"no packet for 320ms from 10:24:19.271" + sending + "11", ""},
		{"ua-b stops, the capture lacks what it sent after", inPaused, sentUp(func(at time.Time) bool { return at.Before(paused[first-1].At) }), "", dst,
			"no packet for 320ms from 10:24:19.271" + unshown, ""},
		{"ua-b stops for good", read(ended), ended, "", dst, "no packet for 719.529157ms from 10:24:19.271" + unshown, ""},
		{"ua-b stops, then the relay", read(heldOn), heldOn, "", dst, "no packet for 520ms from 10:24:19.271" + sending + "20", ""},
		{"ua-b stops, then the relay drops a packet", read(oneDropped), oneDropped, "", dst, "no packet for 320.037ms from 10:24:19.271" + sending + "11", ""},
		{"ua-b sends to another port", read(astray), astray, "", dst, "no packet for 320.11ms from 10:24:19.490" + sending + "1", ""},
		{"ua-b sends, the relay stops", read(dropped), dropped, "", dst, "no packet for 320.11ms from 10:24:19.490" + sending + "16", ""},
		{"no gap", prompt, bridge, "lost", dst, "", ""},
	} {
		fails, voids := Way{Sender: "ua-b", Up: dst2, Down: c.dst, Bridge: c.bridge, Lost: c.lost, Bound: 2 * time.Millisecond}.
			logGaps(c.in, in[0].At, in[len(in)-1].At)
		if got, void := strings.Join(fails, "; "), strings.Join(voids, "; "); got != c.fails || void != c.void {
			t.Errorf("%s: got %q, void %q; want %q, void %q", c.name, got, void, c.fails, c.void)
		}
	}

	// In hidden, the relay stops for 320 ms after a packet that the UA reads
	// 84 ms late, so that no gap in the UA's log is over 300 ms.
	hidden := relayed(bridge, 0)
	for i := range hidden {
		if i >= 2*(first+2) && i%2 == 1 {
			hidden[i].At = hidden[i].At.Add(320 * time.Millisecond)
		}
	}
	inHidden := read(hidden)
	inHidden[first+1].At = inHidden[first+1].At.Add(84 * time.Millisecond)
	for _, c := range []struct {
		name        string
		in          []Packet
		bridge      []capture.UDP
		lost        string
		fails, void string
	}{
		{"a stop that a late read hides", inHidden, hidden, "", "in the bridge capture, no packet for 320.055ms from 10:24:19.490", ""},
		{"the same in a capture that lost a frame", inHidden, hidden, "dropped", "", "in the bridge capture, no packet for 320.055ms from 10:24:19.490, but dropped"},
		{"ua-b stops", inPaused, sentOn, "", "", "in the bridge capture, no packet for 320ms from 10:24:19.270, but ua-b sent the relay no packet for 320ms from 10:24:19.269"},
		{"ua-b stops, then the relay", read(heldOn), heldOn, "", "in the bridge capture, no packet for 520ms from 10:24:19.270", ""},
		{"ua-b sends, the relay stops", read(dropped), dropped, "", "in the bridge capture, no packet for 320.11ms from 10:24:19.490", ""},
		{"ua-b stops for good", read(ended), append(slices.Clone(ended), capture.UDP{At: in[len(in)-1].At}), "", "in the bridge capture, no packet for 719.629157ms from 10:24:19.270", ""},
		{"the capture ends", read(ended), ended, "", "", "in the bridge capture, no packet for 719.629157ms from 10:24:19.270, but the capture ends there"},
		{"the capture ends 300 ms later", read(ended), append(slices.Clone(ended), capture.UDP{At: ended[len(ended)-1].At.Add(MaxGap)}), "", "", "in the bridge capture, no packet for 719.629157ms from 10:24:19.270, but the capture ends there"},
		{"the relay sends no more", read(unsent(flowing, first, len(in))), unsent(flowing, first, len(in)), "", "in the bridge capture, no packet for 719.629157ms from 10:24:19.270", ""},
		{"the relay sends nothing before", read(unsent(flowing, 0, first)), unsent(flowing, 0, first), "", "in the bridge capture, no packet for 579.657602ms from 10:24:18.911", ""},
		{"the capture lacks packets that the UA logged", read(flowing), dropped, "", "", "in the bridge capture, no packet for 320.11ms from 10:24:19.490, but the UA logged packets there that the capture lacks"},
		{"the relay stops, and the capture lacks an earlier packet", read(dropped), unsent(dropped, 5, 6), "", "in the bridge capture, no packet for 320.11ms from 10:24:19.490", ""},
		{"the UA read late", in, flowing, "", "", ""},
		{"no gap", read(flowing), flowing, "", "", ""},
	} {
		w := Way{Sender: "ua-b", Up: dst2, Down: dst, Bridge: c.bridge, Lost: c.lost, Bound: 2 * time.Millisecond}
		fails, voids := w.relayGaps(c.in, in[0].At, in[len(in)-1].At)
		if got, void := strings.Join(fails, "; "), strings.Join(voids, "; "); got != c.fails || void != c.void {
			t.Errorf("%s: got %q, void %q; want %q, void %q", c.name, got, void, c.fails, c.void)
		}
	}
	w := Way{Up: dst2, Down: dst, Bridge: hidden, Bound: 2 * time.Millisecond}
	if fails, voids := w.logGaps(inHidden, in[0].At, in[len(in)-1].At); len(fails)+len(voids) != 0 {
		t.Errorf("the hidden stop: the log alone gives %q, void %q, want nothing", fails, voids)
	}
}

func TestArrivalGap(t *testing.T) {
	_, in := fixture(t)
	first, last := in[0].At, in[5].At
	late := slices.Clone(in)
	for i := 3; i < 6; i++ {
		late[i].At = late[i].At.Add(400 * time.Millisecond)
	}
	for _, c := range []struct {
		name     string
		in       []Packet
		from, to time.Time
		fail     bool
	}{
		{"whole call", in, first, last, false},
		{"300 ms after the last", in, first, last.Add(MaxGap), false},
		{"301 ms after the last", in, first, last.Add(MaxGap + time.Millisecond), true},
		{"301 ms before the first", in, first.Add(-MaxGap - time.Millisecond), last, true},
		{"400 ms gap", late, first, late[5].At, true},
		{"400 ms gap after the window", late, first, late[2].At, false},
	} {
		if err := ArrivalGap(c.in, c.from, c.to); (err != nil) != c.fail {
			t.Errorf("%s: got %v, want failure %t", c.name, err, c.fail)
		}
	}
}

func TestTransit(t *testing.T) {
	out, in := fixture(t)
	early := slices.Clone(in)
	early[4].At = out[4].At.Add(-2 * time.Millisecond)
	for _, c := range []struct {
		name       string
		in         []Packet
		bound, eps time.Duration
		fail       bool
	}{
		{"within the bound", in, 10 * time.Millisecond, 0, false},
		{"5.47 ms over 5 ms", in, 5 * time.Millisecond, 0, true},
		{"5.47 ms over 5 ms, clocks 1 ms apart", in, 5 * time.Millisecond, time.Millisecond, false},
		{"2 ms before sending, clocks 1 ms apart", early, 10 * time.Millisecond, time.Millisecond, true},
		{"2 ms before sending, clocks 3 ms apart", early, 10 * time.Millisecond, 3 * time.Millisecond, false},
	} {
		if err := Transit(out, c.in, c.bound, c.eps); (err != nil) != c.fail {
			t.Errorf("%s: got %v, want failure %t", c.name, err, c.fail)
		}
	}
}

func TestTransitUnpaired(t *testing.T) {
	out, in := fixture(t)
	other := slices.Clone(in)
	for i := range other {
		other[i].SSRC++
	}
	for _, in := range [][]Packet{nil, other} {
		if err := Transit(out, in, 10*time.Millisecond, 0); !errors.Is(err, ErrUnpaired) {
			t.Errorf("%d packets, none sent: got %v, want %v", len(in), err, ErrUnpaired)
		}
	}
}

func TestPayloadMatch(t *testing.T) {
	out, in := fixture(t)
	if err := Payloads(out, in); err != nil {
		t.Errorf("the fixture: %v", err)
	}
	for _, c := range []struct {
		name   string
		change func(p *Packet)
		want   string
	}{
		{"another payload", func(p *Packet) { p.Sum = in[0].Sum }, "sent with"},
		{"PCMA", func(p *Packet) { p.PT = 8 }, "sent with"},
		{"another sequence number", func(p *Packet) { p.Seq = 4 }, "never sent"},
		{"another timestamp", func(p *Packet) { p.TS = 800 }, "never sent"},
		{"another SSRC", func(p *Packet) { p.SSRC++ }, "never sent"},
	} {
		got := slices.Clone(in)
		c.change(&got[3])
		if err := Payloads(out, got); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
}

// A line that a failed write of sipua cut anywhere, with the line that
// sipua then writes, is no packet or message.
func TestReadLost(t *testing.T) {
	for name, read := range map[string]func(string) (int, error){
		"media/rtp-in.tsv": func(p string) (int, error) { ps, err := ReadPackets(p); return len(ps), err },
		"m13/ua-a/sip.log": func(p string) (int, error) { ls, err := ReadSIPLog(p); return len(ls), err },
	} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitAfter(strings.TrimSuffix(string(b), "\n")+"\n", "\n")
		path := filepath.Join(t.TempDir(), "log")
		for cut := 1; cut < len(lines[1])-1; cut++ {
			log := lines[0] + lines[1][:cut] + "\n1 lines lost\n" + strings.Join(lines[2:], "")
			if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
				t.Fatal(err)
			}
			n, err := read(path)
			if want := len(lines) - 2; n != want || err == nil || !strings.Contains(err.Error(), "line 2: ") || !strings.Contains(err.Error(), "line 3: ") {
				t.Errorf("%s with %q: read %d lines, error %v; want %d, and lines 2 and 3 named", name, lines[1][:cut], n, err, want)
			}
		}
	}
}

func TestHolds(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	a, b, proxy := netip.MustParseAddrPort("10.89.0.221:5060"), netip.MustParseAddrPort("10.89.0.223:5060"), netip.MustParseAddrPort("10.89.0.222:5060")
	// msg is a message that src sent ms after t0, with the direction sent,
	// and that reached dst with got.
	msg := func(ms int, src, dst netip.AddrPort, start string, cseq int, sent, got string) []capture.UDP {
		at := t0.Add(time.Duration(ms) * time.Millisecond)
		text := func(dir string) []byte {
			return fmt.Appendf(nil, "%s\r\nCall-ID: c\r\nCSeq: %d INVITE\r\nContent-Type: application/sdp\r\n\r\nv=0\r\nc=IN IP4 10.89.0.1\r\nm=audio 4000 RTP/AVP 0\r\na=%s\r\n", start, cseq, dir)
		}
		return []capture.UDP{{At: at, Src: src, Dst: proxy, Payload: text(sent)}, {At: at, Src: proxy, Dst: dst, Payload: text(got)}}
	}
	const invite, ok, busy = "INVITE sip:ua SIP/2.0", "SIP/2.0 200 OK", "SIP/2.0 491 Request Pending"
	ask := func(ms, cseq int, dir string) []capture.UDP { return msg(ms, a, b, invite, cseq, dir, dir) }
	answer := func(ms, cseq int, dir string) []capture.UDP { return msg(ms, b, a, ok, cseq, dir, dir) }
	// late has the message b arrive d ms after it was sent.
	late := func(b []capture.UDP, d int) []capture.UDP {
		b[1].At = b[1].At.Add(time.Duration(d) * time.Millisecond)
		return b
	}
	hold, held := ask(100, 2, "inactive"), answer(110, 2, "inactive")
	resume, resumed := ask(900, 3, "sendrecv"), answer(910, 3, "sendrecv")
	bad := ask(900, 3, "sendrecv")
	bad[1].Payload = bytes.Replace(bad[1].Payload, []byte("IN IP4"), []byte("IN IP6"), 1)
	badOK := answer(910, 3, "sendrecv")
	badOK[1].Payload = bytes.Replace(badOK[1].Payload, []byte("IN IP4"), []byte("IN IP6"), 1)
	ack := msg(915, a, b, "ACK sip:ua SIP/2.0", 3, "", "")
	for i := range ack {
		ack[i].Payload = []byte("ACK sip:ua SIP/2.0\r\nCall-ID: c\r\nCSeq: 3 ACK\r\n\r\n")
	}
	const badWhy = "ua-b sent ua-a a resume with a=sendrecv at 04:00:00.910, and what ua-a got at 04:00:00.910 cannot be read: sdp: unsupported address type \"IP6\", IPv4 only"
	badSent := capture.UDP{At: bad[0].At, Src: a, Dst: proxy, Payload: bad[1].Payload}
	plain := answer(905, 3, "sendrecv")[0]
	plain.Payload = bytes.Replace(plain.Payload, []byte("application/sdp"), []byte("text/plain"), 1)
	other := msg(895, a, b, invite, 3, "sendrecv", "inactive")[1:]
	other[0].Payload = bytes.Replace(other[0].Payload, []byte("Call-ID: c"), []byte("Call-ID: d"), 1)
	garbled := bytes.Replace(resume[1].Payload, []byte("Call-ID: c"), []byte("Call-ID: c\r\nCall-ID: c"), 1)
	altered := msg(500, a, b, invite, 3, "inactive", "sendrecv")
	keepalive := capture.UDP{At: resume[1].At, Src: proxy, Dst: b, Payload: []byte("\r\n\r\n")}
	const sent = "ua-a sent ua-b a resume with a=sendrecv at 04:00:00."
	const wrong = "ua-b got a resume with a=sendrecv at 04:00:00.500, and ua-a sent it with a=inactive"
	const unread = "a message at 04:00:00.900 that cannot be read: sip: repeated Call-ID header"
	for _, c := range []struct {
		name        string
		bridge      [][]capture.UDP
		a, b        string // the holds of each UA
		fails, void string // of both UAs
	}{
		{"a hold", [][]capture.UDP{hold, held, resume, resumed}, "110-910", "100-900", "", ""},
		{"its messages came again", [][]capture.UDP{hold, held, ask(600, 2, "inactive"), answer(610, 2, "inactive"), resume, resumed}, "110-910", "100-900", "", ""},
		{"they came again after the resume", [][]capture.UDP{hold, held, resume, resumed, ask(950, 2, "inactive"), answer(960, 2, "inactive"), ask(1900, 4, "sendrecv"), answer(1910, 4, "sendrecv")},
			"110-910", "100-900", "", ""},
		{"two messages asked for the hold", [][]capture.UDP{hold, held, ask(500, 5, "inactive"), answer(510, 5, "inactive"), resume, resumed}, "110-910", "100-900", "", ""},
		{"ua-a refused an INVITE of ua-b with that number", [][]capture.UDP{msg(50, a, b, busy, 2, "inactive", "inactive"), hold, held, resume, resumed}, "110-910", "100-900", "", ""},
		{"a hold that ua-b did not answer", [][]capture.UDP{hold, resume, resumed}, "", "", "", ""},
		{"ua-b refused the first resume", [][]capture.UDP{hold, held, ask(500, 3, "sendrecv"), msg(510, b, a, busy, 3, "sendrecv", "sendrecv"), ask(900, 4, "sendrecv"), answer(910, 4, "sendrecv")},
			"110-910", "100-900", "", ""},
		{"ua-b did not answer the resume", [][]capture.UDP{hold, held, resume}, "", "100-3000", "", sent + "900, and ua-b got it at 04:00:00.900 but the capture has no answer to it"},
		{"ua-b answered only the second resume, and a second hold has none", [][]capture.UDP{hold, held, ask(500, 3, "sendrecv"), ask(900, 4, "sendrecv"), answer(910, 4, "sendrecv"), ask(1000, 5, "inactive"), answer(1010, 5, "inactive")},
			"110-910", "100-900", "", sent + "500, and ua-b got it at 04:00:00.500 but the capture has no answer to it"},
		{"a hold that is not planned", [][]capture.UDP{ask(100, 7, "inactive"), answer(110, 7, "inactive"), resume, resumed}, "", "", "", ""},
		{"no resume", [][]capture.UDP{hold, held}, "", "", "", ""},
		{"a resume after the judged time", [][]capture.UDP{hold, held, ask(5000, 3, "sendrecv"), answer(5010, 3, "sendrecv")}, "", "", "", ""},
		{"the planned INVITE asked for no hold", [][]capture.UDP{ask(100, 2, "sendrecv"), answer(110, 2, "sendrecv"), resume, resumed}, "", "", "", ""},
		{"the offer changed on its way", [][]capture.UDP{msg(100, a, b, invite, 2, "sendonly", "inactive"), held, resume, resumed}, "", "", "", ""},
		{"the answer changed on its way", [][]capture.UDP{hold, msg(110, b, a, ok, 2, "recvonly", "inactive"), resume, resumed}, "", "100-900", "", ""},
		{"the hold took 200 ms to arrive", [][]capture.UDP{late(ask(100, 2, "inactive"), 200), answer(310, 2, "inactive"), resume, resumed}, "310-910", "300-900", "", ""},
		{"the capture lacks the hold as it was sent", [][]capture.UDP{hold[1:], held, resume, resumed}, "", "", "", ""},
		{"the capture lacks the offer", [][]capture.UDP{held, resume, resumed}, "", "", "", ""},
		{"ua-b's own hold with that number", [][]capture.UDP{msg(100, b, a, invite, 2, "inactive", "inactive"), msg(110, a, b, ok, 2, "inactive", "inactive"),
			msg(900, b, a, invite, 3, "sendrecv", "sendrecv"), msg(910, a, b, ok, 3, "sendrecv", "sendrecv")}, "", "", "", ""},
		{"a resume that took 300 ms", [][]capture.UDP{hold, held, late(ask(900, 3, "sendrecv"), 300), answer(1210, 3, "sendrecv")}, "110-1210", "100-900", "", ""},
		{"a resume that took 301 ms", [][]capture.UDP{hold, held, late(ask(900, 3, "sendrecv"), 301), answer(1210, 3, "sendrecv")}, "110-1210", "100-1201", "",
			sent + "900, and ua-b got it at 04:00:01.201, 301ms later"},
		{"a resume that did not arrive", [][]capture.UDP{hold, held, resume[:1]}, "", "100-3000", sent + "900, which did not reach it", ""},
		{"a resume that ua-b answered, but the capture lacks as it arrived", [][]capture.UDP{hold, held, resume[:1], resumed, ask(950, 4, "sendrecv"), answer(960, 4, "sendrecv")}, "110-910", "100-900", "",
			sent + "900, which ua-b answered, but the capture lacks it as ua-b got it"},
		{"ua-b did not answer the resume, then the hold is not whole", [][]capture.UDP{hold, held, ask(500, 7, "sendrecv"), {{At: bad[1].At, Dst: b, Payload: bad[1].Payload}, plain}}, "", "", "",
			sent + "500, and ua-b got it at 04:00:00.500 but the capture has no answer to it"},
		{"the same, and a second hold without a resume", [][]capture.UDP{hold, held, ask(500, 7, "sendrecv"), {{At: bad[1].At, Dst: b, Payload: bad[1].Payload}, plain}, ask(1000, 5, "inactive"), answer(1010, 5, "inactive")}, "", "", "",
			sent + "500, and ua-b got it at 04:00:00.500 but the capture has no answer to it"},
		{"a resume that arrived as no SIP", [][]capture.UDP{hold, held, resume[:1], {{At: resume[1].At, Src: proxy, Dst: b, Payload: garbled}}}, "", "100-3000", "", sent + "900, and ua-b got " + unread},
		{"a resume that did not arrive, and others that do not count", [][]capture.UDP{{{At: hold[0].At, Dst: b, Payload: garbled}}, hold, held, resume[:1], {keepalive, {At: keepalive.At, Dst: a, Payload: garbled}}},
			"", "100-3000", sent + "900, which did not reach it", ""},
		{"ua-b's 200 to the resume did not arrive", [][]capture.UDP{hold, held, resume, resumed[:1]}, "110-910", "100-900", "ua-b sent ua-a a resume with a=sendrecv at 04:00:00.910, which did not reach it", ""},
		{"ua-b's 200 to the resume arrived unreadable", [][]capture.UDP{hold, held, resume, badOK}, "110-3000", "100-900", "", badWhy},
		{"the same, and ua-a sent an ACK", [][]capture.UDP{hold, held, resume, badOK, ack}, "110-910", "100-900", "", badWhy},
		{"a resume that did not arrive, and one that did", [][]capture.UDP{hold, held, ask(500, 3, "sendrecv")[:1], ask(900, 4, "sendrecv"), answer(910, 4, "sendrecv")},
			"110-910", "100-900", sent + "500, which did not reach it", ""},
		{"a resume that changed on its way, and one that did not", [][]capture.UDP{hold, held, msg(500, a, b, invite, 3, "sendrecv", "inactive"), answer(510, 3, "inactive"),
			ask(900, 4, "sendrecv"), answer(910, 4, "sendrecv")}, "", "100-500", sent + "500, and ua-b got it with a=inactive", ""},
		{"a resume that arrived unreadable", [][]capture.UDP{hold, held, bad, resumed}, "110-910", "100-900", "",
			sent + `900, and what ua-b got at 04:00:00.900 cannot be read: sdp: unsupported address type "IP6", IPv4 only`},
		{"an SDP in the hold that cannot be read", [][]capture.UDP{hold, held, {{At: bad[1].At, Dst: b, Payload: bad[1].Payload}, plain}, ask(950, 4, "sendrecv"), answer(960, 4, "sendrecv")}, "110-960", "", "", ""},
		{"an SDP in the hold that cannot be read and that ua-b did not answer", [][]capture.UDP{hold, held, {{At: bad[1].At, Dst: b, Payload: bad[1].Payload}}, ask(950, 4, "sendrecv"), answer(960, 4, "sendrecv")}, "110-960", "100-950", "", ""},
		{"a refresh of the hold that arrived as a resume and that ua-b did not answer", [][]capture.UDP{hold, held, altered, ask(900, 4, "sendrecv"), answer(910, 4, "sendrecv")}, "110-910", "100-900", wrong, ""},
		{"a refresh of the hold that arrived as a resume", [][]capture.UDP{hold, held, altered, answer(510, 3, "inactive"), ask(900, 4, "sendrecv"), answer(910, 4, "sendrecv")}, "", "",
			wrong, ""},
		{"a resume that was sent before the hold arrived", [][]capture.UDP{late(ask(100, 2, "inactive"), 200), answer(310, 2, "inactive"), late(ask(200, 3, "sendrecv"), 200), answer(410, 3, "sendrecv")}, "310-410", "", "", ""},
		{"a resume of another call with that number", [][]capture.UDP{hold, held, other, resume, resumed}, "110-910", "100-900", "", ""},
		{"a resume that was sent unreadable", [][]capture.UDP{hold, held, {badSent, resume[1]}, resumed}, "110-910", "", "",
			"ua-b got a resume with a=sendrecv at 04:00:00.900, and it cannot be read as ua-a sent it"},
		{"the capture lacks the resume as it was sent", [][]capture.UDP{hold, held, resume[1:], resumed}, "110-910", "",
			"ua-b got a resume with a=sendrecv at 04:00:00.900, and ua-a sent none in the capture, which is whole from 04:00:00.100 to 04:00:00.910", ""},
		{"a resume that was sent as no SIP", [][]capture.UDP{hold, held, {{At: resume[0].At, Src: a, Dst: proxy, Payload: garbled}}, resume[1:], resumed}, "110-910", "", "",
			"ua-b got a resume with a=sendrecv at 04:00:00.900, and the capture lacks it as ua-a sent it, but has " + unread},
		{"the capture lacks a resume of ua-b as it was sent", [][]capture.UDP{hold, held, msg(900, b, a, invite, 3, "sendrecv", "sendrecv")[1:], msg(910, a, b, ok, 3, "sendrecv", "sendrecv")}, "", "100-910",
			"ua-a got a resume with a=sendrecv at 04:00:00.900, and ua-b sent none in the capture, which is whole from 04:00:00.100 to 04:00:00.910", ""},
	} {
		var fails, voids []string
		for _, w := range []Way{{Sender: "ua-a", Peer: "ua-b", SIP: a, PeerSIP: b}, {Sender: "ua-b", Peer: "ua-a", SIP: b, PeerSIP: a}} {
			w.Call, w.Holds, w.Bridge = "c", []uint32{2, 5}, slices.Concat(c.bridge...)
			slices.SortStableFunc(w.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
			var got []string
			hs, f, v := w.holds(t0.Add(3 * time.Second))
			fails, voids = append(fails, f...), append(voids, v...)
			for _, h := range hs {
				got = append(got, fmt.Sprintf("%d-%d", h.from.Sub(t0).Milliseconds(), h.to.Sub(t0).Milliseconds()))
			}
			want := c.a
			if w.Sender == "ua-b" {
				want = c.b
			}
			if strings.Join(got, " ") != want {
				t.Errorf("%s: %s has the holds %q, want %q", c.name, w.Sender, got, want)
			}
		}
		if got, void := strings.Join(fails, "; "), strings.Join(voids, "; "); got != c.fails || void != c.void {
			t.Errorf("%s: got %q, void %q; want %q, void %q", c.name, got, void, c.fails, c.void)
		}
	}
	lossy := Way{Sender: "ua-b", Peer: "ua-a", SIP: b, PeerSIP: a, Call: "c", Holds: []uint32{2}, Bridge: slices.Concat(hold, held, altered), Lost: "a frame is lost"}
	if _, fails, voids := lossy.holds(t0.Add(3 * time.Second)); strings.Join(fails, "; ") != wrong || voids != nil {
		t.Errorf("a refresh that arrived as a resume, in a capture with a lost frame: got %q, void %q; want %q", fails, voids, wrong)
	}
	for bridge, want := range map[*[]capture.UDP]string{
		{resume[0]}:             sent + "900, which did not reach it, but a frame is lost",
		{resume[1], resumed[0]}: "ua-b got a resume with a=sendrecv at 04:00:00.900, and the capture lacks it as ua-a sent it",
	} {
		lossy.Bridge = slices.Concat(hold, held, *bridge)
		if _, fails, voids := lossy.holds(t0.Add(3 * time.Second)); fails != nil || strings.Join(voids, "; ") != want {
			t.Errorf("a capture with a lost frame: got %q, void %q; want void %q", fails, voids, want)
		}
	}
	// ua-b's 200 has a=inactive, but the capture shows it from another port.
	moved := msg(50, b, a, ok, 1, "inactive", "inactive")
	moved[0].Src = netip.AddrPortFrom(b.Addr(), 40000)
	w := Way{Sender: "ua-a", Peer: "ua-b", SIP: a, PeerSIP: b, Call: "c", Bridge: slices.Concat(ask(10, 1, "sendrecv"), moved)}
	const want = ", as the 200 to INVITE at 04:00:00.050 asked with a=inactive, and the capture lacks it as ua-b sent it"
	if told, note := w.told(gap{t0.Add(100 * time.Millisecond), t0.Add(500 * time.Millisecond)}); told != "" || note != want {
		t.Errorf("a 200 of ua-b from another port: told %q, note %q; want the note %q", told, note, want)
	}
}
