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

package x04

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// invite is a transaction of call a from sec on: ua-a offers dir with
// CSeq n and SDP version n from media port, and ua-b accepts, each
// message over both hops through Kamailio.
func invite(sec float64, n int, dir string, port int) []capture.UDP {
	const a, kamailio, b = "10.77.0.21:5060", "10.77.0.10:5060", "10.77.0.22:5060"
	sdp := func(ip string, port int) string {
		return fmt.Sprintf("v=0\r\no=- 1 %d IN IP4 %s\r\ns=-\r\nc=IN IP4 %[2]s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\na=%s\r\n", n, ip, port, dir)
	}
	var out []capture.UDP
	for i, m := range []struct{ src, dst, start, method, body string }{
		{a, kamailio, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "INVITE", sdp("10.77.0.21", port)},
		{kamailio, b, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "INVITE", sdp("10.77.0.11", 20000)},
		{b, kamailio, "SIP/2.0 200 OK", "INVITE", sdp("10.77.0.22", 4000)},
		{kamailio, a, "SIP/2.0 200 OK", "INVITE", sdp("10.77.0.11", 20002)},
		{a, kamailio, "ACK sip:ua-b@10.77.0.22 SIP/2.0", "ACK", ""},
		{kamailio, b, "ACK sip:ua-b@10.77.0.22 SIP/2.0", "ACK", ""},
	} {
		to := ";tag=t"
		if n == 1 && i < 2 {
			to = ""
		}
		out = append(out, sipAt(sec+0.01*float64(i), m.src, m.dst, m.start, fmt.Sprint(n, " ", m.method), to, m.body))
	}
	return out
}

// sipAt is a message of call-a.
func sipAt(sec float64, src, dst, start, cseq, to, body string) capture.UDP {
	u := udp(sec, src, dst)
	u.Payload = fmt.Appendf(nil, "%s\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK%s\r\nFrom: <sip:ua-a@10.77.0.10>;tag=f\r\nTo: <sip:ua-b@10.77.0.10>%s\r\n"+
		"Call-ID: call-a\r\nCSeq: %s\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", start, src, strings.Fields(cseq)[0], to, cseq, len(body), body)
	return u
}

func TestResumeAudio(t *testing.T) {
	setUp, hold, resume := invite(10.5, 1, "sendrecv", 4000), invite(13, 2, "inactive", 4000), invite(33, 3, "sendrecv", 4000)
	bye := func(sec float64) capture.UDP {
		return sipAt(sec, "10.77.0.21:5060", "10.77.0.10:5060", "BYE sip:ua-b@10.77.0.22 SIP/2.0", "4 BYE", ";tag=t", "")
	}
	refused := slices.Clone(resume[:1])
	refused = append(refused, sipAt(33.1, "10.77.0.10:5060", "10.77.0.21:5060", "SIP/2.0 481 Call/Transaction Does Not Exist", "3 INVITE", ";tag=t", ""))
	drops := map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(400), `{"KernelDrops": 2, "DropsKnown": true, "Signaled": true}`)}
	row10 := func(sec float64) map[string]string {
		return map[string]string{"steps.txt": at(10).Format(time.RFC3339Nano) + " row 2\n" + at(sec).Format(time.RFC3339Nano) + " row 10\n" + at(300).Format(time.RFC3339Nano) + " done\n"}
	}
	silence := func(t *testing.T, ua string) {
		pcm := spoken("a")
		clear(pcm[5*8000 : 6*8000])
		writeWAV(t, filepath.Join(ua, "a-callee"), pcm)
	}
	for _, tc := range []struct {
		name, want string
		sip        []capture.UDP
		files      map[string]string
		change     func(t *testing.T, ua string)
	}{
		{"resumed", "holds", slices.Concat(setUp, hold, resume, []capture.UDP{bye(41)}), nil, nil},
		{"a BYE before row 10", "fail call a had a BYE", slices.Concat(setUp, hold, resume, []capture.UDP{bye(39)}), nil, nil},
		{"the resume refused", "fail call a had a 481", slices.Concat(setUp, hold, refused), nil, nil},
		{"no resume", "fail call a's sip invite 3: only 2 INVITE transactions", slices.Concat(setUp, hold), nil, nil},
		{"the resume without its ACK", "fail call a's sip invite 3: no ACK", slices.Concat(setUp, hold, resume[:4]), nil, nil},
		{"another port of ua-a after the resume", "fail an SDP of call a from 10.77.0.21:5060 to 10.77.0.10:5060 names 10.77.0.21:4002",
			slices.Concat(setUp, hold, invite(33, 3, "sendrecv", 4002)), nil, nil},
		{"no resume, kernel drops", "void call a's sip invite 3, with a hole in the capture", slices.Concat(setUp, hold), drops, nil},
		{"kernel drops", "void the bridge capture's tcpdump exited 0, signaled true, with kernel drops 2", slices.Concat(setUp, hold, resume), drops, nil},
		{"a BYE before row 10, kernel drops", "fail call a had a BYE", slices.Concat(setUp, hold, resume, []capture.UDP{bye(39)}), drops, nil},
		{"no Call-ID", "void call a's resume is not judged: call a has no Call-ID", nil, map[string]string{"ua/a-caller/steps.jsonl": ""}, nil},
		{"no row 10", "void call a's resume is not judged: steps.txt has no row 10", nil, map[string]string{"steps.txt": at(10).Format(time.RFC3339Nano) + " row 2\n"}, nil},
		{"ua-b hears nothing for 1 s after it", "fail ua-b after the resume: acceptance-limit/p-percent", slices.Concat(setUp, hold, resume), nil, silence},
		{"3 s of audio after it", "void ua-a after the resume: observation-requirement/coverage", slices.Concat(setUp, hold, resume), nil, func(t *testing.T, ua string) {
			writeCall(t, filepath.Dir(ua), "a", 250)
		}},
		{"no pause", "void ua-b sent without a pause for the hold", slices.Concat(setUp, hold, resume), nil, func(t *testing.T, ua string) {
			writeCall(t, filepath.Dir(ua), "a", 100)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := row10(40)
			files["ua/a-caller/steps.jsonl"] = `{"id": "invite", "callID": "call-a"}` + "\n"
			maps.Copy(files, tc.files)
			dir := crosstalkRun(t, append(threeCalls(), tc.sip...), files)
			if tc.change != nil {
				tc.change(t, filepath.Join(dir, "ua"))
			}
			if o, err := ResumeAudio(dir, "main"); err != nil || !first(o, "x04-a-resume-audio", tc.want) {
				t.Errorf("ResumeAudio() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	lackingFiles(t, func() string {
		files := row10(40)
		files["ua/a-caller/steps.jsonl"] = `{"id": "invite", "callID": "call-a"}` + "\n"
		return crosstalkRun(t, slices.Concat(threeCalls(), setUp, hold, resume), files)
	}, func(dir string) (g1.Observation, error) { return ResumeAudio(dir, "main") },
		"capture/bridge.pcap", "steps.txt", "ua/a-caller/steps.jsonl", "ua/a-caller/rtp-in.tsv", "ua/a-callee/rtp-out.tsv", "ua/a-callee/recv.wav")
}
