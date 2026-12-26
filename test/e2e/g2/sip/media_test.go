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
	const gap = "no packet for 303.955431ms from 10:24:19.270"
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
		{"more than 300 ms in the capture too", in, waited(MaxGap + time.Microsecond), "", dst, gap, ""},
		{"304 ms in the capture too", in, waited(304 * time.Millisecond), "", dst, gap, ""},
		{"the relay stops after the late packet", inStopped, stopped, "", dst, "",
			gap + ", but at most 219.855ms without one in the bridge capture, 84.100431ms less: the UA read them late"},
		{"the relay stops, then sends the last packet again", inLast, sentLast, "", dst, "no packet for 401ms from 10:24:19.271", ""},
		{"the relay stops, then sends one of two resent packets", inTwo, sentTwo, "", dst, "no packet for 401ms from 10:24:19.258", ""},
		{"a capture that lost a frame", in, bridge, "dropped", dst, gap, ""},
		{"a packet that the UA did not log", in, slices.Insert(slices.Clone(bridge), first, capture.UDP{At: bridge[first].At, Dst: dst, Payload: rtpHeader(extra)}), "", dst,
			gap + ", and packets of the bridge capture there that its log lacks: 1", ""},
		{"no packet before the gap captured", in, without(first - 1), "", dst, gap, ""},
		{"no packet after the gap captured", in, without(first), "", dst, gap, ""},
		{"none logged before the gap", in[first:], bridge, "", dst, "no packet for 663.791433ms from 10:24:18.911", ""},
		{"none logged after the gap", in[:first], bridge, "", dst, "no packet for 719.595757ms from 10:24:19.270", ""},
		{"no capture", in, nil, "", dst, gap, ""},
		{"packets to another UA", in, bridge, "", netip.MustParseAddrPort("10.89.0.222:4000"), gap, ""},
		{"ua-b stops", inPaused, sentOn, "", dst, "", "no packet for 320ms from 10:24:19.271, but ua-b sent the relay no packet for 320ms from 10:24:19.269"},
		{"ua-b stops, in a capture that lost a frame", inPaused, sentOn, "dropped", dst, "no packet for 320ms from 10:24:19.271", ""},
		{"ua-b stops, the capture lacks what it sent", inPaused, paused, "", dst, "no packet for 320ms from 10:24:19.271", ""},
		{"ua-b stops, the capture lacks what it sent before", inPaused, sentUp(func(at time.Time) bool { return at.After(paused[first-1].At) }), "", dst,
			"no packet for 320ms from 10:24:19.271", ""},
		{"ua-b stops, the capture lacks what it sent after", inPaused, sentUp(func(at time.Time) bool { return at.Before(paused[first-1].At) }), "", dst,
			"no packet for 320ms from 10:24:19.271", ""},
		{"ua-b stops for good", read(ended), ended, "", dst, "no packet for 719.529157ms from 10:24:19.271", ""},
		{"ua-b stops, then the relay", read(heldOn), heldOn, "", dst, "no packet for 520ms from 10:24:19.271", ""},
		{"ua-b stops, then the relay drops a packet", read(oneDropped), oneDropped, "", dst, "no packet for 320.037ms from 10:24:19.271", ""},
		{"ua-b sends to another port", read(astray), astray, "", dst, "no packet for 320.11ms from 10:24:19.490", ""},
		{"ua-b sends, the relay stops", read(dropped), dropped, "", dst, "no packet for 320.11ms from 10:24:19.490", ""},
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
		{"ua-b stops for good", read(ended), ended, "", "in the bridge capture, no packet for 719.629157ms from 10:24:19.270", ""},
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
