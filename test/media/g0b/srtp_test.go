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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/srtp"
)

// srtpRun is a run of F05 variant.
type srtpRun struct {
	dir   string
	r     runjson.Run
	files []runjson.File
	keys  srtp.Keys
	sip   []capture.UDP
}

var mAudio = regexp.MustCompile(`m=audio (\d+) RTP/AVP([^\r]*)\r\n`)

// newSRTPRun writes the run's files in dir.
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
	_, _, ok := g0a.SIPCall(sip, top, m01)
	if !ok {
		t.Fatal("the fixture lacks an SDP")
	}
	s.sip = sip
	s.pcap(t, "kamailio", sip)
	for _, vm := range []string{"cp", "worker-a", "ua-2"} {
		h := runjson.CaptureHealth{Capture: runjson.ID("tap-lm-" + vm)}
		h.Ready.CarriesSIP, h.Ready.InviteAndOK, h.Ready.OK, h.Stop.OK, h.Drops.OK = true, true, true, true, true
		s.r.CaptureHealth = append(s.r.CaptureHealth, h)
	}
	s.r.CaseID, s.r.Variant = "F05", runjson.Variant(variant)
	return s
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
		{"no answer in the capture", g0a.ReplayID, func(t *testing.T, s *srtpRun) {
			sip := slices.DeleteFunc(s.sip, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) })
			s.pcap(t, "kamailio", sip)
		}, "void", "lacks an SDP of the call"},
		{"a cut tap", g0a.ReplayID, health("cp"), "void", "tap-lm-cp may lack packets"},
		{"an unknown variant", "other", nil, "void", "no rule for variant"},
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
			j := srtpJudgment(s.dir, s.r, s.files)
			if j.Result != tc.want || !strings.Contains(fmt.Sprint(j.Reasons), tc.reason) || (tc.reason == "") != (j.Reasons == nil) {
				t.Errorf("result %s, reasons %q; want %s with %q", j.Result, j.Reasons, tc.want, tc.reason)
			}
		})
	}
}
