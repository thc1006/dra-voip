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
	"encoding/base64"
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

// uaEnd is the last line of a whole pjsua.log.
const uaEnd = "PJSUA destroyed...\n"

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
	switch variant {
	case g0a.ReplayID:
		s.relay, s.callee = append(s.relay, s.relay[:2]...), append(s.callee, s.callee[:2]...)
		writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), strings.Repeat("strm "+replayLine+"\n", 2)+uaEnd)
	}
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
	c, err := srtp.New(s.keys[from])
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Protect([]byte{0x80, 0, 0, seq, 0, 0, 0, seq, 0, 0, 0, 7, 0xff}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return capture.UDP{At: time.Unix(1797482077, int64(seq)), Src: from, Dst: to, Payload: b}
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

func TestSRTPJudgment(t *testing.T) {
	health := func(vm string) func(*testing.T, *srtpRun) {
		return func(_ *testing.T, s *srtpRun) {
			i := slices.IndexFunc(s.r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == runjson.ID("tap-lm-"+vm) })
			s.r.CaptureHealth[i].Drops.OK = false
		}
	}
	for _, tc := range []struct {
		name, variant string
		change        func(*testing.T, *srtpRun)
		want          runjson.JudgmentResult
		reason        string
	}{
		{"refused", g0a.ReplayID, nil, "holds", ""},
		{"the relay kept the replay", g0a.ReplayID, func(_ *testing.T, s *srtpRun) { s.callee = s.callee[:3] }, "holds", ""},
		{"ua-b took one", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), replayLine+"\n"+uaEnd)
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
		{"a cut tap", g0a.ReplayID, health("ua-2"), "void", "tap-lm-ua-2 may lack packets"},
		{"an unknown variant", "other", nil, "void", "no rule for variant"},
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
