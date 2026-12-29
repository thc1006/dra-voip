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
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// newDTLSRun is newSRTPRun of M01-DTLS.
func newDTLSRun(t *testing.T, dir string) *srtpRun {
	t.Helper()
	s := newSRTPRun(t, dir, "")
	s.r.CaseID = "M01-DTLS"
	crypto := regexp.MustCompile(`a=crypto:[^\r]*`)
	for i, u := range s.sip {
		if !crypto.Match(u.Payload) {
			continue
		}
		// The relay has one certificate for both legs.
		n := u.Src.Addr().As4()[3]
		b := bytes.Replace(u.Payload, []byte("RTP/SAVP"), []byte("UDP/TLS/RTP/SAVP"), 1)
		s.setSDP(i, crypto.ReplaceAll(b, fmt.Appendf(nil, "a=setup:actpass\r\na=fingerprint:SHA-256 %02X%s", n, strings.Repeat(":4A", 31))))
	}
	s.pcap(t, "kamailio", s.sip)
	return s
}

// setSDP makes b, whose body has another length, packet i of the SIP.
func (s *srtpRun) setSDP(i int, b []byte) {
	_, body, _ := bytes.Cut(b, []byte("\r\n\r\n"))
	s.sip[i].Payload = regexp.MustCompile(`Content-Length: *\d+`).ReplaceAll(b, fmt.Appendf(nil, "Content-Length: %d", len(body)))
}

func TestDTLSJudgment(t *testing.T) {
	sdp := func(t *testing.T, s *srtpRun, src byte, from, to string) {
		n := 0
		for i, u := range s.sip {
			if u.Src.Addr().As4()[3] == src && bytes.Contains(u.Payload, []byte(from)) {
				s.setSDP(i, bytes.Replace(u.Payload, []byte(from), []byte(to), 1))
				n++
			}
		}
		if n == 0 {
			t.Fatalf("no SDP from .%d with %q", src, from)
		}
	}
	relayPlain := func(t *testing.T, s *srtpRun) { sdp(t, s, 10, "UDP/TLS/RTP/SAVP", "RTP/AVP") }
	noAnswer := func(_ *testing.T, s *srtpRun) {
		s.sip = slices.DeleteFunc(s.sip, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) })
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *srtpRun)
		want   runjson.JudgmentResult
		reason []string
	}{
		{"both legs", nil, "void", []string{"the RTP of the legs is not judged"}},
		{"an answer without DTLS", func(t *testing.T, s *srtpRun) { sdp(t, s, 22, "UDP/TLS/RTP/SAVP", "RTP/AVP") }, "fail", []string{"the SDP of 10.77.0.22", "is not of DTLS-SRTP"}},
		{"an SDES key too", func(t *testing.T, s *srtpRun) {
			sdp(t, s, 21, "a=setup", "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:x\r\na=setup")
		}, "fail", []string{"the SDP of 10.77.0.21", "is not of DTLS-SRTP"}},
		{"two fingerprints", func(t *testing.T, s *srtpRun) {
			sdp(t, s, 21, "a=setup", "a=fingerprint:SHA-256 00\r\na=setup")
		}, "fail", []string{"the SDP of 10.77.0.21", "is not of DTLS-SRTP"}},
		{"ua-a's fingerprint sent on", func(t *testing.T, s *srtpRun) {
			sdp(t, s, 10, "SHA-256 0A", "SHA-256 15")
		}, "fail", []string{"gave the other side the fingerprint of 10.77.0.21"}},
		{"ua-b's fingerprint sent on", func(t *testing.T, s *srtpRun) {
			sdp(t, s, 10, "SHA-256 0A", "SHA-256 16")
		}, "fail", []string{"gave the other side the fingerprint of 10.77.0.22"}},
		{"ua-a's fingerprint sent on in lower case", func(t *testing.T, s *srtpRun) {
			sdp(t, s, 10, "SHA-256 0A", "sha-256 15")
		}, "fail", []string{"gave the other side the fingerprint of 10.77.0.21"}},
		{"a relay without DTLS", relayPlain, "fail", []string{"the SDP of 10.77.0.11:2008 is not", "the SDP of 10.77.0.11:2060 is not"}},
		{"a relay without DTLS and no answer in the capture", func(t *testing.T, s *srtpRun) {
			relayPlain(t, s)
			noAnswer(t, s)
		}, "fail", []string{"the SDP of 10.77.0.11:2008 is not", "lacks an SDP of the call"}},
		{"an answer without DTLS and then one with it", func(t *testing.T, s *srtpRun) {
			good := slices.Clone(s.sip)
			sdp(t, s, 22, "UDP/TLS/RTP/SAVP", "RTP/AVP")
			s.sip = append(s.sip, good...)
		}, "fail", []string{"the SDP of 10.77.0.22", "is not of DTLS-SRTP"}},
		{"an answer with another fingerprint later", func(t *testing.T, s *srtpRun) {
			first := slices.Clone(s.sip)
			sdp(t, s, 22, "SHA-256 16", "SHA-256 17")
			s.sip = append(first, s.sip...)
		}, "fail", []string{"the SDP of 10.77.0.22", "is not of DTLS-SRTP"}},
		{"no answer in the capture", noAnswer, "void", []string{"lacks an SDP of the call"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newDTLSRun(t, t.TempDir())
			if tc.change != nil {
				tc.change(t, s)
			}
			s.pcap(t, "kamailio", s.sip)
			j := srtpJudgment(s.dir, s.r, s.files)
			got := fmt.Sprint(j.Reasons)
			for _, r := range tc.reason {
				if !strings.Contains(got, r) {
					t.Errorf("reasons %q lack %q", j.Reasons, r)
				}
			}
			if j.Result != tc.want {
				t.Errorf("result %s, reasons %q; want %s", j.Result, j.Reasons, tc.want)
			}
		})
	}
}

// A formal run of M01-DTLS has a path-srtp judgment.
func TestJudgeFormalDTLS(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	newDTLSRun(t, dir)
	srtpRunJSON(t, dir, "M01-DTLS", "")
	r, err := JudgeFormal(dir, oracle.Params{}, srtpPath, srtpFiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-srtp" }) || r.Verdict.Value != "INVALID" {
		t.Errorf("verdict %+v, judgments %+v; want INVALID with path-srtp", r.Verdict, r.Judgments)
	}
}
