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

package g0b

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/srtp"
)

// srtpRun is a run of F05 variant whose legs carried RTP packets 1 to 3,
// and whose injector sent two more, as its relay and callee took them.
type srtpRun struct {
	dir           string
	r             runjson.Run
	files         []runjson.File
	keys          srtp.Keys
	sip           []capture.UDP
	relay, callee []capture.UDP // at their taps
}

var mAudio = regexp.MustCompile(`m=audio (\d+) RTP/AVP([^\r]*)\r\n`)

// newSRTPRun writes the run's files in dir, but for the two taps.
func newSRTPRun(t *testing.T, dir, variant string) *srtpRun {
	t.Helper()
	s := &srtpRun{dir: dir, keys: srtp.Keys{}}
	sip, _, err := capture.ReadUDP(g2SIPNG)
	if err != nil {
		t.Fatal(err)
	}
	for i, u := range sip {
		m := mAudio.FindSubmatch(u.Payload)
		msg, err := sipmsg.Parse(u.Payload)
		if m == nil || err != nil {
			continue
		}
		sdp, err := sipmsg.ParseSDP(msg.Body)
		if err != nil {
			t.Fatal(err)
		}
		at := netip.AddrPortFrom(sdp.ConnAddr, sdp.Audio.Port)
		s.keys[at] = bytes.Repeat([]byte{byte(at.Port()), byte(at.Port() >> 8), at.Addr().As4()[3]}, srtp.KeyLen/3)
		body := bytes.Replace(msg.Body, m[0], fmt.Appendf(nil, "m=audio %s RTP/SAVP%s\r\na=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:%s\r\n",
			m[1], m[2], base64.StdEncoding.EncodeToString(s.keys[at])), 1)
		head := bytes.TrimSuffix(u.Payload, msg.Body)
		sip[i].Payload = append(regexp.MustCompile(`Content-Length: *\d+`).ReplaceAll(head, fmt.Appendf(nil, "Content-Length: %d", len(body))), body...)
	}
	top := g2Topology()
	top.Sets["ua-a"] = 390960
	writeFile(t, filepath.Join(s.dir, g0a.CallFile), `{"caller": "ua-a", "callee": "ua-b", "duration": "20s"}`)
	if err := lab.WriteRecord(filepath.Join(s.dir, topologyFile), top); err != nil {
		t.Fatal(err)
	}
	_, legs, ok := g0a.SIPCall(sip, top, m01)
	if !ok {
		t.Fatal("the fixture lacks an SDP")
	}
	s.sip = sip
	s.pcap(t, "kamailio", sip)
	for seq := range byte(3) {
		s.relay = append(s.relay, s.pkt(t, legs.Caller, legs.RelayForCaller, seq))
		s.callee = append(s.callee, s.pkt(t, legs.RelayForCallee, legs.Callee, seq))
	}
	writeFile(t, filepath.Join(s.dir, "injections", variant+".readings.txt"), "sent 0 0 1\nsent 1 160 2\n")
	errs := 0
	switch variant {
	case g0a.ReplayID:
		s.relay, s.callee = append(s.relay, s.relay[:2]...), append(s.callee, s.callee[:2]...)
		writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), strings.Repeat("strm "+replayLine+"\n", 2)+pjsuaEnd)
	case g0a.WrongKeyID:
		errs = 2
		s.relay = append(s.relay, s.forged(t, legs.Caller, legs.RelayForCaller, 3), s.forged(t, legs.Caller, legs.RelayForCaller, 4))
	}
	s.query(t, legs.RelayForCaller.Port(), errs)
	writeFile(t, filepath.Join(s.dir, "g2", "relay-1.log"), badTagLog)
	s.files = []runjson.File{{ID: "g2-relay-1-log", Path: "g2/relay-1.log"}}
	for _, vm := range []string{"cp", "worker-a", "ua-2"} {
		h := runjson.CaptureHealth{Capture: runjson.ID("tap-lm-" + vm)}
		h.Ready.CarriesSIP, h.Ready.InviteAndOK, h.Ready.OK, h.Stop.OK, h.Drops.OK = true, true, true, true, true
		s.r.CaptureHealth = append(s.r.CaptureHealth, h)
	}
	s.r.CaseID, s.r.Variant = "F05", runjson.Variant(variant)
	return s
}

func (s *srtpRun) pkt(t *testing.T, from, to netip.AddrPort, seq byte) capture.UDP {
	t.Helper()
	return s.pktOf(t, from, to, seq, 0xff)
}

// pktOf is pkt with the payload audio.
func (s *srtpRun) pktOf(t *testing.T, from, to netip.AddrPort, seq, audio byte) capture.UDP {
	t.Helper()
	c, err := srtp.New(s.keys[from])
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Protect([]byte{0x80, 0, 0, seq, 0, 0, 0, seq, 0, 0, 0, 7, audio}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return capture.UDP{At: time.Unix(1797482077, int64(seq)), Src: from, Dst: to, Payload: b}
}

// forged is pkt under a key that no SDP has.
func (s *srtpRun) forged(t *testing.T, from, to netip.AddrPort, seq byte) capture.UDP {
	t.Helper()
	other := &srtpRun{keys: srtp.Keys{from: make([]byte, srtp.KeyLen)}}
	return other.pkt(t, from, to, seq)
}

func (s *srtpRun) pcap(t *testing.T, host string, udps []capture.UDP) {
	t.Helper()
	vm, err := lab.G0b().HostOf(host)
	if err != nil {
		t.Fatal(err)
	}
	pcap, _, _, _ := captureFiles(s.dir, lab.MediaTap(vm.Name))
	writeFile(t, pcap, "")
	pcaptest.WriteUDP(t, pcap, udps)
}

func (s *srtpRun) query(t *testing.T, port uint16, errs int) {
	t.Helper()
	writeFile(t, filepath.Join(s.dir, g0a.QueryFile("ua-a")), fmt.Sprintf("d4:tagsd1:ad6:mediasld7:streamsld10:local porti%de5:statsd6:errorsi%deeeeeeeee", port, errs))
}

// A tap's capture that is cut, missing or empty is void, not one without
// packets.
func TestTap(t *testing.T) {
	s := newSRTPRun(t, t.TempDir(), g0a.ReplayID)
	s.pcap(t, "relay-1", s.relay)
	file, _, _, _ := captureFiles(s.dir, "lm-worker-a")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		file []byte // nil for none
		why  string
	}{
		{"whole", b, ""},
		{"cut", b[:len(b)-5], "tap-lm-worker-a ends inside a record"},
		{"cut frame", pcaptest.SnapLast(b), "tap-lm-worker-a has 1 frames cut short"},
		{"empty", []byte{}, "EOF"},
		{"missing", nil, "no such file"},
	} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if tc.file != nil {
			writeFile(t, file, string(tc.file))
		}
		c := srtpCheck{dir: s.dir, r: s.r}
		_, whole := c.tap("relay-1")
		if got := fmt.Sprint(c.voids); whole != (tc.why == "") || !strings.Contains(got, tc.why) || whole != (c.voids == nil) {
			t.Errorf("%s: whole %t, voids %s; want %q", tc.name, whole, got, tc.why)
		}
	}
}

func TestSRTPJudgment(t *testing.T) {
	health := func(vm string) func(*testing.T, *srtpRun) {
		return func(_ *testing.T, s *srtpRun) {
			i := slices.IndexFunc(s.r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == runjson.ID("tap-lm-"+vm) })
			s.r.CaptureHealth[i].Drops.OK = false
		}
	}
	crossed := func(t *testing.T, s *srtpRun) { s.callee = append(s.callee, s.callee[2]) }
	for _, tc := range []struct {
		name, variant string
		change        func(*testing.T, *srtpRun)
		want          runjson.JudgmentResult
		reason        string
	}{
		{"refused", g0a.ReplayID, nil, "holds", ""},
		{"refused", g0a.WrongKeyID, nil, "holds", ""},
		{"the relay kept the replay", g0a.ReplayID, func(_ *testing.T, s *srtpRun) { s.callee = s.callee[:3] }, "holds", ""},
		{"ua-b took one", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), replayLine+"\n"+pjsuaEnd)
		}, "fail", "ua-b logged 1 of the 2 replayed packets"},
		{"no log of ua-b", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			if err := os.Remove(filepath.Join(s.dir, "ua-b", "out", "pjsua.log")); err != nil {
				t.Fatal(err)
			}
		}, "void", "pjsua.log"},
		{"an empty log of ua-b", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), "")
		}, "void", "the pjsua.log of ua-b is cut"},
		{"a cut log of ua-b", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), replayLine+"\n")
		}, "void", "the pjsua.log of ua-b is cut"},
		{"one more than a cut tap of the relay has", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			s.callee = append(s.callee, s.pkt(t, s.callee[0].Src, s.callee[0].Dst, 9))
			health("worker-a")(t, s)
		}, "void", "tap-lm-worker-a may lack packets"},
		{"the relay sent one of its own", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			s.callee = append(s.callee, s.pkt(t, s.callee[0].Src, s.callee[0].Dst, 9))
		}, "fail", "relay-1 sent ua-b 4 packets of the caller's 3"},
		{"nothing at ua-b", g0a.ReplayID, func(_ *testing.T, s *srtpRun) { s.callee = nil }, "void", "the tap of ua-b has no packet of the call"},
		{"nothing injected", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			writeFile(t, filepath.Join(s.dir, "injections", g0a.ReplayID+".readings.txt"), "")
			s.relay, s.callee = s.relay[:3], s.callee[:3]
		}, "void", "0 of the 0 injected packets"},
		{"no answer in the capture", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			sip := slices.DeleteFunc(s.sip, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) })
			s.pcap(t, "kamailio", sip)
		}, "void", "lacks an SDP of the call"},
		{"an unknown variant", "other", nil, "void", "no rule for variant"},
		{"one crossed", g0a.WrongKeyID, crossed, "fail", "relay-1 sent ua-b 1 packets beside the caller's"},
		{"one crossed under the wrong key", g0a.WrongKeyID, func(t *testing.T, s *srtpRun) {
			s.callee = append(s.callee, s.forged(t, s.callee[0].Src, s.callee[0].Dst, 3))
		}, "fail", "relay-1 sent ua-b 1 packets with a wrong tag"},
		{"one more to another port", g0a.WrongKeyID, func(t *testing.T, s *srtpRun) {
			to := s.relay[0].Dst
			s.relay = append(s.relay, s.forged(t, s.relay[0].Src, netip.AddrPortFrom(to.Addr(), to.Port()+2), 5))
		}, "holds", ""},
		{"one crossed at a cut tap", g0a.WrongKeyID, func(t *testing.T, s *srtpRun) { crossed(t, s); health("ua-2")(t, s) }, "fail", "relay-1 sent ua-b 1 packets beside the caller's"},
		{"a cut tap", g0a.WrongKeyID, health("ua-2"), "void", "tap-lm-ua-2 may lack packets"},
		{"no errors counted", g0a.WrongKeyID, func(t *testing.T, s *srtpRun) { s.query(t, s.relay[0].Dst.Port(), 0) }, "fail", "relay-1 counted 0 errors for 2 packets"},
		{"no count", g0a.WrongKeyID, func(t *testing.T, s *srtpRun) { s.query(t, 1, 2) }, "void", "no error count of port"},
		{"no line in the relay's log", g0a.WrongKeyID, func(t *testing.T, s *srtpRun) {
			writeFile(t, filepath.Join(s.dir, "g2", "relay-1.log"), "x\n")
		}, "void", "the log of relay-1 has no"},
		{"no log of the relay", g0a.WrongKeyID, func(_ *testing.T, s *srtpRun) { s.files = nil }, "void", "no log of relay-1"},
		{"one did not arrive", g0a.WrongKeyID, func(_ *testing.T, s *srtpRun) { s.relay = s.relay[:4] }, "void", "1 of the 2 injected packets reached relay-1"},
		{"none arrived", g0a.ReplayID, func(_ *testing.T, s *srtpRun) { s.relay, s.callee = s.relay[:3], s.callee[:3] }, "void", "0 of the 2 injected packets"},
		{"a leg without a key", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			sip, _, err := capture.ReadUDP(g2SIPNG)
			if err != nil {
				t.Fatal(err)
			}
			s.pcap(t, "kamailio", sip)
		}, "fail", "has no key of the profile's suite"},
	} {
		t.Run(tc.variant+" "+tc.name, func(t *testing.T) {
			s := newSRTPRun(t, t.TempDir(), tc.variant)
			if tc.change != nil {
				tc.change(t, s)
			}
			if tc.name != "a leg without a key" {
				s.pcap(t, "relay-1", s.relay)
				s.pcap(t, "ua-b", s.callee)
			}
			j := srtpJudgment(s.dir, s.r, s.files)
			if j.Result != tc.want || !strings.Contains(fmt.Sprint(j.Reasons), tc.reason) || (tc.reason == "") != (j.Reasons == nil) {
				t.Errorf("result %s, reasons %q; want %s with %q", j.Result, j.Reasons, tc.want, tc.reason)
			}
		})
	}
}

// badTagLog is relay-1's log of packets with a wrong tag.
const badTagLog = "[c1]: [srtp] " + badTagLine + "\n"

// srtpFiles and srtpPath are the files and the path judgment that a formal
// run over SRTP has beside its path-srtp.
var (
	srtpFiles = []runjson.File{
		{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json", SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2},
		{ID: "g2-relay-1-log", Kind: "component-log", Path: "g2/relay-1.log", SHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(badTagLog)))), Bytes: int64(len(badTagLog))},
	}
	srtpPath = []runjson.Judgment{{ID: "path-offered", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}}
)

// A formal run of F05 passes only with its path-srtp judgment.
func TestJudgeFormalF05(t *testing.T) {
	for _, variant := range []string{g0a.ReplayID, g0a.WrongKeyID} {
		dir := formalDir(t, "", "{}", 0)
		s := newSRTPRun(t, dir, variant)
		s.pcap(t, "relay-1", s.relay)
		s.pcap(t, "ua-b", s.callee)
		srtpRunJSON(t, dir, "F05", variant)
		for _, want := range []struct {
			verdict runjson.VerdictValue
			result  runjson.JudgmentResult
		}{{"PASS", "holds"}, {"INVALID", "void"}} {
			r, err := JudgeFormal(dir, oracle.Params{}, srtpPath, srtpFiles, nil)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-srtp" })
			if i < 0 || r.Judgments[i].Result != want.result || r.Verdict.Value != want.verdict {
				t.Errorf("%s: verdict %+v, judgments %+v; want %s with path-srtp %s", variant, r.Verdict, r.Judgments, want.verdict, want.result)
			}
			// Without the readings nothing shows what was injected.
			writeFile(t, filepath.Join(dir, "injections", variant+".readings.txt"), "")
		}
	}
}

// srtpRunJSON makes the run.json of formalDir in dir one of caseID variant,
// with the whole captures that path-srtp and path-no-handshake read.
func srtpRunJSON(t *testing.T, dir, caseID, variant string) {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(f)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	r.CaseID, r.Variant = caseID, runjson.Variant(variant)
	first, health := r.Captures[0], r.CaptureHealth[0]
	r.Captures, r.CaptureHealth = r.Captures[1:], r.CaptureHealth[1:] // ua-1's is not whole
	for i := range r.Directions {
		l := &r.Directions[i].Loss
		l.SenderToRelay.CaptureIncomplete, l.RelayToReceiver.CaptureIncomplete, l.EndToEnd.CaptureIncomplete = nil, nil, nil
	}
	for _, vm := range []string{"cp", "worker-a", "ua-1", "ua-2"} {
		c, h := first, health
		c.ID = runjson.ID("tap-lm-" + vm)
		last := h.Stop.IntervalEnd.Add(250 * time.Millisecond)
		c.LastPacketAt = &last
		h.Capture, h.Expect, h.Stop.OK = c.ID, "", true
		r.Captures, r.CaptureHealth = append(r.Captures, c), append(r.CaptureHealth, h)
	}
	var b bytes.Buffer
	if err := r.Encode(&b); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "run.json"), b.String())
	writeFile(t, filepath.Join(dir, "g2", "relay-1.log"), badTagLog)
	relist(t, dir)
}
