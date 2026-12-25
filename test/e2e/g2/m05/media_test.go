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

package m05

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var (
	testBatch = oracle.Batch{DDirMs: map[string]float64{"ua-a/relay-1/ua-b": 2, "ua-b/relay-1/ua-a": 2}}
	// Where R takes the media of ua-a and of ua-b.
	forA, forB = netip.MustParseAddrPort("10.77.0.11:30000"), netip.MustParseAddrPort("10.77.0.11:30010")
	// Where ua-a and ua-b take it.
	uaA = netip.AddrPortFrom(testTopology.UAs[0].IP, testTopology.UAs[0].RTPPort)
	uaB = netip.AddrPortFrom(testTopology.UAs[1].IP, testTopology.UAs[1].RTPPort)
)

// c1Files are what a run keeps of c1 besides its SIP: the media on R's
// node, and what each UA logged as received.
type c1Files struct {
	rtp  []capture.UDP
	in   map[string][]capture.UDP
	sip  string                         // ua-a's sip.log
	edit map[string]func([]byte) []byte // of a file's content, by name; nil leaves the file out
}

func (f c1Files) write(t *testing.T, dir string) {
	t.Helper()
	files := map[string][]byte{"rtp.pcap": pcapOf(t, f.rtp),
		"rtp.pcap.stderr": captured(len(f.rtp)), "c1-1/ua-a/out/sip.log": []byte(f.sip)}
	for ua, in := range f.in {
		var log strings.Builder
		for _, u := range in {
			seq := binary.BigEndian.Uint16(u.Payload[2:])
			fmt.Fprintf(&log, "%s\t%s\t%s\t%d\t%d\t%d\t0\tfalse\t%064d\n", u.At.Format(time.RFC3339Nano), u.Src, u.Dst, 7, seq, uint32(seq)*160, 0)
		}
		files["c1-1/"+ua+"/out/rtp-in.tsv"] = []byte(log.String())
	}
	for name, b := range files {
		if edit, ok := f.edit[name]; ok {
			if edit == nil {
				continue
			}
			b = edit(b)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// c1Call returns the SIP and the files of a c1 without a gap: from 1 to 80
// a packet each way every 100 ms, but from ua-b none from 45 to 50, while
// ua-a holds the call.
func c1Call() ([]capture.UDP, c1Files) {
	port := testTopology.SIPPort
	a, b := netip.AddrPortFrom(testTopology.UAs[0].IP, port), netip.AddrPortFrom(testTopology.UAs[1].IP, port)
	kam := netip.AddrPortFrom(testTopology.Kamailio.IP, port)
	msg := func(i int, src, dst netip.AddrPort, start string, cseq int, method string, media netip.AddrPort, dir string) capture.UDP {
		body, totag, kind := "", "", ""
		if dir != "" {
			body = fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %[1]s\r\ns=-\r\nc=IN IP4 %[1]s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\na=%s\r\n", media.Addr(), media.Port(), dir)
			kind = "Content-Type: application/sdp\r\n"
		}
		if cseq > 1 || strings.HasPrefix(start, "SIP") {
			totag = ";tag=b"
		}
		return datagram(i, src, dst, fmt.Sprintf("%s\r\nCall-ID: m05c1-a\r\nCSeq: %d %s\r\nFrom: <sip:ua-a@10.77.10.21>;tag=a\r\nTo: <sip:ua-b@10.77.10.22>%s\r\n%sContent-Length: %d\r\n\r\n%s",
			start, cseq, method, totag, kind, len(body), body))
	}
	mediaA, mediaB := netip.AddrPortFrom(a.Addr(), testTopology.UAs[0].RTPPort), netip.AddrPortFrom(b.Addr(), testTopology.UAs[1].RTPPort)
	var sips []capture.UDP
	f := c1Files{in: map[string][]capture.UDP{}}
	for _, r := range []struct {
		at, cseq   int
		ask, reply string
	}{{1, 1, "sendrecv", "sendrecv"}, {45, 2, "sendonly", "recvonly"}, {50, 3, "sendrecv", "sendrecv"}} {
		const invite, ok = "INVITE sip:ua-b@10.77.10.22 SIP/2.0", "SIP/2.0 200 OK"
		sips = append(sips, msg(r.at, a, kam, invite, r.cseq, "INVITE", mediaA, r.ask), msg(r.at, kam, b, invite, r.cseq, "INVITE", forB, r.ask),
			msg(r.at, b, kam, ok, r.cseq, "INVITE", mediaB, r.reply), msg(r.at, kam, a, ok, r.cseq, "INVITE", forA, r.reply))
		at := sec(float64(r.at)).Format(time.RFC3339Nano)
		f.sip += fmt.Sprintf("%s send %s (%d INVITE)\n%[1]s recv %[4]s (%[3]d INVITE)\n", at, invite, r.cseq, ok)
	}
	sips = append(sips, msg(80, a, kam, "BYE sip:ua-b@10.77.10.22 SIP/2.0", 4, "BYE", mediaA, ""))
	for i := range 790 {
		at := sec(1).Add(time.Duration(i) * 100 * time.Millisecond)
		for _, w := range []struct {
			to               string
			src, up, by, dst netip.AddrPort
		}{{"ua-b", mediaA, forA, forB, mediaB}, {"ua-a", mediaB, forB, forA, mediaA}} {
			if w.to == "ua-a" && !at.Before(sec(45)) && at.Before(sec(50)) {
				continue
			}
			p := make([]byte, 172)
			p[0], p[11] = 0x80, 7
			binary.BigEndian.PutUint16(p[2:], uint16(i))
			binary.BigEndian.PutUint32(p[4:], uint32(i)*160)
			down := capture.UDP{At: at.Add(time.Millisecond), Src: w.by, Dst: w.dst, Payload: p}
			f.rtp = append(f.rtp, capture.UDP{At: at, Src: w.src, Dst: w.up, Payload: p}, down)
			f.in[w.to] = append(f.in[w.to], down)
		}
	}
	return sips, f
}

// drop removes the packets to dst from from to to, in seconds.
func drop(us []capture.UDP, dst netip.AddrPort, from, to float64) []capture.UDP {
	return slices.DeleteFunc(slices.Clone(us), func(u capture.UDP) bool { return u.Dst == dst && !u.At.Before(sec(from)) && u.At.Before(sec(to)) })
}

// stop has both UAs send nothing for 2 s from 60 on.
func (f *c1Files) stop() {
	for i := range f.rtp {
		if !f.rtp[i].At.Before(sec(60)) {
			f.rtp[i].At = f.rtp[i].At.Add(2 * time.Second)
		}
	}
	f.rtp = slices.DeleteFunc(f.rtp, func(u capture.UDP) bool { return !u.At.Before(sec(80)) })
	f.in = map[string][]capture.UDP{}
	for ua, dst := range map[string]netip.AddrPort{"ua-a": uaA, "ua-b": uaB} {
		f.in[ua] = slices.DeleteFunc(slices.Clone(f.rtp), func(u capture.UDP) bool { return u.Dst != dst })
	}
}

func TestC1Media(t *testing.T) {
	relayGap := func(_ *[]capture.UDP, f *c1Files) {
		f.rtp, f.in["ua-b"] = drop(f.rtp, uaB, 60, 60.5), drop(f.in["ua-b"], uaB, 60, 60.5)
	}
	bothStop := func(_ *[]capture.UDP, f *c1Files) { f.stop() }
	const logB = "c1-1/ua-b/out/rtp-in.tsv"
	cut := errors.New("bridge.pcap ends inside a record")
	until := func(us []capture.UDP, end float64) []capture.UDP {
		return slices.DeleteFunc(us, func(u capture.UDP) bool { return u.At.After(sec(end)) })
	}
	for _, tc := range []struct {
		name   string
		change func(sips *[]capture.UDP, f *c1Files)
		lost   error
		result runjson.JudgmentResult
		reason string
	}{
		{"no gap but the hold", func(*[]capture.UDP, *c1Files) {}, nil, "holds", ""},
		{"R sends ua-b nothing for 0.5 s", relayGap, nil, "fail", "packets of the bridge capture that ua-a sent the relay then: 6"},
		{"R sends ua-a nothing for 0.5 s in the drain", func(_ *[]capture.UDP, f *c1Files) {
			f.rtp, f.in["ua-a"] = drop(f.rtp, uaA, 42, 42.5), drop(f.in["ua-a"], uaA, 42, 42.5)
		}, nil, "fail", "c1, ua-b to ua-a: "},
		{"R sends ua-b nothing in the hold", func(_ *[]capture.UDP, f *c1Files) {
			f.rtp, f.in["ua-b"] = drop(f.rtp, uaB, 46, 46.5), drop(f.in["ua-b"], uaB, 46, 46.5)
		}, nil, "fail", "c1, ua-a to ua-b: "},
		{"both UAs stop for 2 s", bothStop, nil, "void", "but ua-a sent the relay no packet for 2.1s"},
		{"both UAs stop for 2 s, in a capture that is not whole", bothStop, cut, "fail",
			"whether ua-a stopped sending is not known: bridge.pcap ends inside a record"},
		{"no BYE in a whole capture", func(sips *[]capture.UDP, _ *c1Files) { *sips = until(*sips, 79) }, nil, "void", "lacks the 200 to c1's INVITE or its BYE"},
		{"no 200", func(sips *[]capture.UDP, _ *c1Files) { *sips = (*sips)[:3] }, nil, "void", "lacks the 200 to c1's INVITE or its BYE"},
		{"only the 200s to the hold and the resume", func(sips *[]capture.UDP, _ *c1Files) { *sips = slices.Delete(*sips, 3, 4) }, cut,
			"void", "lacks the 200 to c1's INVITE or its BYE"},
		{"the BYE 0.5 s after the 200", func(sips *[]capture.UDP, _ *c1Files) {
			*sips = slices.Delete(*sips, 4, 12)
			(*sips)[4].At = sec(1.5)
		}, nil, "void", "nothing of c1 can be judged"},
		{"no rtp.pcap", func(_ *[]capture.UDP, f *c1Files) { f.edit = map[string]func([]byte) []byte{"rtp.pcap": nil} }, nil, "void", "open ./rtp.pcap: "},
		{"a gap in a capture that is not whole, and none in the log", func(_ *[]capture.UDP, f *c1Files) {
			f.rtp = drop(f.rtp, uaB, 60, 60.5)
		}, cut, "void", "bridge.pcap ends inside a record"},
		{"five lines of ua-b's log cannot be read", func(_ *[]capture.UDP, f *c1Files) {
			f.edit = map[string]func([]byte) []byte{logB: func(b []byte) []byte {
				ls := strings.SplitAfter(string(b), "\n")
				return []byte(strings.Join(slices.Replace(ls, 300, 305, "\x00\n", "\x00\n", "\x00\n", "\x00\n", "\x00\n"), ""))
			}}
		}, nil, "void", "line 301: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sips, f := c1Call()
			tc.change(&sips, &f)
			dir := t.TempDir()
			f.write(t, dir)
			o := c1Media(dir, testTopology, sips, tc.lost, []string{"m05c1-a"}, testBatch)
			if o.Result != tc.result || !strings.Contains(fmt.Sprint(o.Reasons), tc.reason) {
				t.Errorf("%s %v, want %s with %q", o.Result, o.Reasons, tc.result, tc.reason)
			}
		})
	}
	sips, f := c1Call()
	dir := t.TempDir()
	f.write(t, dir)
	if o := c1Media(dir, testTopology, sips, nil, []string{"m05c1-a"}, oracle.Batch{}); !strings.Contains(fmt.Sprint(o.Reasons), "no transit bound for ua-a/relay-1/ua-b") {
		t.Errorf("without a bound: %s %v", o.Result, o.Reasons)
	}
}

// The silence of a planned hold is void when bridge.pcap does not prove
// what happened in it, ua-a's log has the hold, and ua-b was silent in it
// and no longer. What the capture shows to be wrong still fails.
func TestC1UnseenHold(t *testing.T) {
	const logA = "c1-1/ua-a/out/sip.log"
	unseen := fmt.Errorf("bridge.pcap lacks 1 requests %w", errUnseen)
	// What AllFrames returns for a file of 9 frames and this stderr.
	printed := func(format string, args ...any) error {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "stderr"), fmt.Appendf(nil, "tcpdump: listening on br\n"+format, args...), 0o600); err != nil {
			t.Fatal(err)
		}
		return g2.AllFrames(dir, "bridge.pcap", "stderr", capture.Stats{Frames: 9})
	}
	const counts = "%d packets captured\n%[1]d packets received by filter\n%[2]d packets dropped by kernel\n"
	drops := printed(counts, 9, 2)
	noHold := func(sips *[]capture.UDP, _ *c1Files) { *sips = slices.Delete(*sips, 4, 8) }
	edit := func(name string, change func([]byte) []byte) func(*[]capture.UDP, *c1Files) {
		return func(sips *[]capture.UDP, f *c1Files) {
			noHold(sips, f)
			f.edit = map[string]func([]byte) []byte{name: change}
		}
	}
	const allLost = "in the hold that ua-a's log has, and the bridge capture lacks the INVITE of the hold from ua-a, the INVITE of the hold to ua-b, ua-b's 200 to the hold"
	const mayBe = "in what may be the hold, which ua-a's log does not show whole"
	noResume := func(b []byte) []byte { return b[:bytes.LastIndex(b[:len(b)-1], []byte("\n"))+1] }
	// stopB takes out what ua-b sends from from to to.
	stopB := func(f *c1Files, from, to float64) {
		f.rtp, f.in["ua-a"] = drop(f.rtp, uaA, from, to), drop(f.in["ua-a"], uaA, from, to)
		f.rtp = drop(f.rtp, forB, from, to)
	}
	for _, tc := range []struct {
		name   string
		change func(sips *[]capture.UDP, f *c1Files)
		lost   error
		result runjson.JudgmentResult
		reason string
	}{
		{"a cut capture lacks the hold", noHold, errors.New("bridge.pcap ends inside a record"), "void", allLost},
		{"a capture with a lost fragment lacks the hold", noHold, errors.New("bridge.pcap has 1 fragments not put together"), "void", allLost},
		{"a capture with kernel drops lacks the hold", noHold, drops, "void", allLost},
		{"a capture whose tcpdump was killed between two frames lacks the hold", noHold, printed(""), "void", allLost},
		{"a capture without its last frames lacks the hold", noHold, printed(counts, 10, 0), "void", allLost},
		{"it lacks the hold's way to ua-b", func(sips *[]capture.UDP, _ *c1Files) { *sips = slices.Delete(*sips, 5, 6) }, drops,
			"void", "lacks the INVITE of the hold to ua-b"},
		{"it lacks the resume", func(sips *[]capture.UDP, _ *c1Files) { *sips = slices.Delete(*sips, 8, 12) }, drops,
			"void", "lacks the INVITE of the resume from ua-a, the INVITE of the resume to ua-b, ua-b's 200 to the resume"},
		{"a whole capture lacks the hold", noHold, nil, "fail", "c1, ua-b to ua-a: "},
		{"a capture that lost nothing and goes on after the hold lacks it", noHold, unseen, "fail", "c1, ua-b to ua-a: "},
		{"the capture has all of the hold, but it changed on its way", func(sips *[]capture.UDP, _ *c1Files) {
			(*sips)[5].Payload = bytes.Replace((*sips)[5].Payload, []byte("a=sendonly"), []byte("a=inactive"), 1)
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"the hold changed on its way, and the capture lacks the resume's INVITE from ua-a", func(sips *[]capture.UDP, _ *c1Files) {
			(*sips)[5].Payload = bytes.Replace((*sips)[5].Payload, []byte("a=sendonly"), []byte("a=inactive"), 1)
			*sips = slices.Delete(*sips, 8, 9)
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"the resume changed on its way, and the capture lacks ua-b's 200 to the hold", func(sips *[]capture.UDP, _ *c1Files) {
			(*sips)[9].Payload = bytes.Replace((*sips)[9].Payload, []byte("a=sendrecv"), []byte("a=recvonly"), 1)
			*sips = slices.Delete(*sips, 6, 7)
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"the hold reached ua-b as no hold, and the capture lacks its INVITE from ua-a", func(sips *[]capture.UDP, _ *c1Files) {
			(*sips)[5].Payload = bytes.Replace((*sips)[5].Payload, []byte("a=sendonly"), []byte("a=sendrecv"), 1)
			*sips = slices.Delete(*sips, 4, 5)
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"ua-b stops 1 s before the hold", func(sips *[]capture.UDP, f *c1Files) {
			noHold(sips, f)
			stopB(f, 44, 45)
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"ua-b goes on 1 s after the resume", func(sips *[]capture.UDP, f *c1Files) {
			noHold(sips, f)
			stopB(f, 50, 51)
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"no sip.log", edit(logA, nil), drops, "void", mayBe + ", and the bridge capture lacks the INVITE of the hold from ua-a"},
		{"a line of sip.log cannot be read", edit(logA, func(b []byte) []byte { return append(b, "x\n"...) }), drops, "void", allLost},
		{"sip.log lacks the 200 to the resume", edit(logA, noResume), drops, "void", mayBe},
		{"sip.log lacks the 200 to the hold", edit(logA, func(b []byte) []byte {
			lines := bytes.SplitAfter(b, []byte("\n"))
			return bytes.Join(slices.Delete(lines, 3, 4), nil)
		}), drops, "void", mayBe},
		{"sip.log has a 488 to the hold", edit(logA, func(b []byte) []byte {
			return bytes.Replace(b, []byte("200 OK (2 "), []byte("488 No (2 "), 1)
		}), drops, "fail", "c1, ua-b to ua-a: "},
		{"sip.log has a 488 to the resume", edit(logA, func(b []byte) []byte {
			return bytes.Replace(b, []byte("200 OK (3 "), []byte("488 No (3 "), 1)
		}), drops, "fail", "c1, ua-b to ua-a: "},
		{"no sip.log, and the capture has a 488 to the resume", func(sips *[]capture.UDP, f *c1Files) {
			f.edit = map[string]func([]byte) []byte{logA: nil}
			for i := range (*sips)[10:12] {
				(*sips)[10+i].Payload = bytes.Replace((*sips)[10+i].Payload, []byte("200 OK"), []byte("488 No"), 1)
			}
			stopB(f, 50, 80)
		}, drops, "fail", "c1, ua-b to ua-a: no packet for 35"},
		{"no sip.log, and the capture lacks the resume too", func(sips *[]capture.UDP, f *c1Files) {
			edit(logA, nil)(sips, f)
			*sips = slices.Delete(*sips, 4, 8)
		}, drops, "void", mayBe},
		{"no sip.log, but a whole capture that lacks the hold", func(sips *[]capture.UDP, f *c1Files) {
			edit(logA, nil)(sips, f)
			*sips = append(*sips, datagram(81, forA, forB, "x"))
		}, nil, "fail", "c1, ua-b to ua-a: "},
		{"no sip.log, and ua-b stops 1 s before the hold that the capture has", func(sips *[]capture.UDP, f *c1Files) {
			f.edit = map[string]func([]byte) []byte{logA: nil}
			stopB(f, 43, 44)
		}, drops, "fail", "c1, ua-b to ua-a: no packet for 1.1s"},
		{"no sip.log, and ua-b stops 1 s after the resume that the capture has", func(sips *[]capture.UDP, f *c1Files) {
			edit(logA, nil)(sips, f)
			stopB(f, 51, 52)
		}, drops, "fail", "c1, ua-b to ua-a: no packet for 1.1s"},
		{"sip.log lacks the 200 to the resume, and ua-b stops 1 s before the hold", func(sips *[]capture.UDP, f *c1Files) {
			edit(logA, noResume)(sips, f)
			stopB(f, 43, 44)
		}, drops, "fail", "c1, ua-b to ua-a: no packet for 1.1s"},
		{"no sip.log, and the hold changed on its way", func(sips *[]capture.UDP, f *c1Files) {
			f.edit = map[string]func([]byte) []byte{logA: nil}
			(*sips)[5].Payload = bytes.Replace((*sips)[5].Payload, []byte("a=sendonly"), []byte("a=inactive"), 1)
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"ua-a too sends nothing for 0.5 s in the hold", func(sips *[]capture.UDP, f *c1Files) {
			noHold(sips, f)
			f.rtp = drop(f.rtp, forA, 46, 46.5)
			f.rtp, f.in["ua-b"] = drop(f.rtp, uaB, 46, 46.5), drop(f.in["ua-b"], uaB, 46, 46.5)
		}, drops, "fail", "c1, ua-a to ua-b: "},
		{"ua-b stops only for the hold's first 0.5 s", func(sips *[]capture.UDP, f *c1Files) {
			noHold(sips, f)
			for i := range 45 {
				u := f.rtp[0]
				u.At, u.Src, u.Dst = sec(45.5+float64(i)/10), uaB, forB
				f.rtp = append(f.rtp, u)
			}
			slices.SortStableFunc(f.rtp, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		}, drops, "fail", "c1, ua-b to ua-a: "},
		{"rtp.pcap lost packets too", edit("rtp.pcap.stderr", func(b []byte) []byte {
			return bytes.Replace(b, []byte("\n0 packets dropped"), []byte("\n2 packets dropped"), 1)
		}), drops, "void", allLost},
		{"only rtp.pcap lost packets, and a whole bridge.pcap lacks the hold", edit("rtp.pcap.stderr", func(b []byte) []byte {
			return bytes.Replace(b, []byte("\n0 packets dropped"), []byte("\n2 packets dropped"), 1)
		}), nil, "fail", "c1, ua-b to ua-a: "},
		{"ua-b sends in the hold", func(sips *[]capture.UDP, f *c1Files) {
			noHold(sips, f)
			for i := range 50 {
				u := f.rtp[0]
				u.At, u.Src, u.Dst = sec(45+float64(i)/10), uaB, forB
				f.rtp = append(f.rtp, u)
			}
			slices.SortStableFunc(f.rtp, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		}, drops, "fail", "c1, ua-b to ua-a: "},
	} {
		sips, f := c1Call()
		tc.change(&sips, &f)
		dir := t.TempDir()
		f.write(t, dir)
		o := c1Media(dir, testTopology, sips, tc.lost, []string{"m05c1-a"}, testBatch)
		if o.Result != tc.result || !strings.Contains(fmt.Sprint(o.Reasons), tc.reason) {
			t.Errorf("%s: %s %v, want %s with %q", tc.name, o.Result, o.Reasons, tc.result, tc.reason)
		}
	}
}
