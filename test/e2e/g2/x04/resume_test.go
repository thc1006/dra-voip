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
	"bytes"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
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
	t.Parallel()
	setUp, hold, resume := invite(10.5, 1, "sendrecv", 4000), invite(13, 2, "inactive", 4000), invite(33, 3, "sendrecv", 4000)
	bye := func(sec float64) capture.UDP {
		return sipAt(sec, "10.77.0.21:5060", "10.77.0.10:5060", "BYE sip:ua-b@10.77.0.22 SIP/2.0", "4 BYE", ";tag=t", "")
	}
	fromB := func(status string) capture.UDP {
		return sipAt(39, "10.77.0.22:5060", "10.77.0.10:5060", "SIP/2.0 "+status, "4 INFO", ";tag=t", "")
	}
	refused := slices.Clone(resume[:1])
	refused = append(refused, sipAt(33.1, "10.77.0.10:5060", "10.77.0.21:5060", "SIP/2.0 481 Call/Transaction Does Not Exist", "3 INVITE", ";tag=t", ""))
	drops := map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(400), `{"KernelDrops": 2, "DropsKnown": true, "Signaled": true}`)}
	// The times of rows 8, 9 and 10.
	rows := func(restart, resume, bye float64) map[string]string {
		var b strings.Builder
		for _, s := range []struct {
			sec  float64
			step string
		}{{10, "row 2"}, {12, "row 7"}, {restart, "row 8"}, {resume, "row 9"}, {bye, "row 10"}, {95, "row 19"}, {300, "done"}} {
			b.WriteString(at(s.sec).Format(time.RFC3339Nano) + " " + s.step + "\n")
		}
		return map[string]string{"steps.txt": b.String()}
	}
	// stopped cuts steps.txt after the row that began at sec.
	stopped := func(sec float64) map[string]string {
		s := rows(14, 32, 40)["steps.txt"]
		i := strings.Index(s, at(sec).Format(time.RFC3339Nano))
		return map[string]string{"steps.txt": s[:i+strings.Index(s[i:], "\n")+1]}
	}
	covers := func(from, to float64) map[string]string {
		return map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(from), at(to), cleanStop)}
	}
	// otherBYE is of another call, otherIP of ua-a at another address.
	otherBYE, otherIP := bye(39), invite(33, 3, "sendrecv", 4000)
	otherBYE.Payload = bytes.Replace(otherBYE.Payload, []byte("Call-ID: call-a"), []byte("Call-ID: call-b"), 1)
	for i := range otherIP[:2] {
		otherIP[i].Payload = bytes.Replace(otherIP[i].Payload, []byte("c=IN IP4 10.77.0.21"), []byte("c=IN IP4 10.77.0.29"), 1)
	}
	timedOut := sipAt(33.1, "10.77.0.10:5060", "10.77.0.21:5060", "SIP/2.0 408 Request Timeout", "3 INVITE", ";tag=t", "")
	failed := []capture.UDP{resume[0], sipAt(33.1, "10.77.0.10:5060", "10.77.0.21:5060", "SIP/2.0 500 Server Internal Error", "3 INVITE", ";tag=t", "")}
	lateOK := slices.Clone(hold)
	for i := range lateOK[2:] {
		lateOK[2+i].At = at(15 + 0.01*float64(i))
	}
	silence := func(t *testing.T, ua string) {
		pcm := spoken("a")
		clear(pcm[5*8000 : 6*8000])
		writeWAV(t, filepath.Join(ua, "a-callee"), pcm)
	}
	// lacks takes from what the UAs of call a sent the packets of 20 ms from
	// one number to another; the hold is after the first 100.
	lacks := func(from, to int) func(*testing.T, string) {
		return func(t *testing.T, ua string) {
			lines := slices.Delete(strings.SplitAfter(packets(400), "\n"), from, to)
			for _, f := range []string{"a-caller", "a-callee"} {
				labfake.WriteFiles(t, map[string]string{filepath.Join(ua, f, "rtp-out.tsv"): strings.Join(lines, "")})
			}
		}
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
		{"ua-a sent no resume", "void call a's sip invite 3, with a hole in the capture or not sent by ua-a: only 2 INVITE transactions", slices.Concat(setUp, hold), nil, nil},
		{"the resume refused, the driver stopped in row 9", "fail call a's sip invite 3", slices.Concat(setUp, hold, refused), stopped(32), nil},
		{"a BYE in the restart, the driver stopped in row 9", "fail call a had a BYE", slices.Concat(setUp, hold, []capture.UDP{bye(25)}), stopped(32), nil},
		{"the driver stopped in row 8", "void steps.txt has no row 9", slices.Concat(setUp, hold), stopped(14), nil},
		{"the resume timed out", "fail call a had a 408", slices.Concat(setUp, hold, resume[:1], []capture.UDP{timedOut}), nil, nil},
		{"the resume refused, labcap exited 1", "fail call a had a 500", slices.Concat(setUp, hold, failed), map[string]string{"labcap.exit": "1\n"}, nil},
		{"a broken row 10", "void steps.txt:", slices.Concat(setUp, hold, resume, []capture.UDP{bye(41)}), map[string]string{"steps.txt": strings.Replace(rows(14, 32, 40)["steps.txt"], "Z row 10", " row 10", 1)}, nil},
		{"ua-b's 481", "fail call a had a 481", slices.Concat(setUp, hold, resume, []capture.UDP{fromB("481 Call/Transaction Does Not Exist")}), nil, nil},
		{"ua-b's 408", "fail call a had a 408", slices.Concat(setUp, hold, resume, []capture.UDP{fromB("408 Request Timeout")}), nil, nil},
		{"another call's BYE", "holds", slices.Concat(setUp, hold, resume, []capture.UDP{otherBYE}), nil, nil},
		{"another address of ua-a after the resume", "fail an SDP of call a from 10.77.0.21:5060 to 10.77.0.10:5060 names 10.77.0.29:4000", slices.Concat(setUp, hold, otherIP), nil, nil},
		{"no SIP of call a", "void call a's sip invite 1, with a hole in the capture or not sent by ua-a", nil, nil, nil},
		{"the resume before the restart", "void ua-a did not send the hold before row 8 and the resume in row 9", slices.Concat(setUp, hold, resume), rows(35, 38, 40), nil},
		{"the hold after the restart", "void ua-a did not send the hold before row 8", slices.Concat(setUp, hold, resume), rows(12.5, 32, 40), nil},
		{"the hold accepted after the restart began", "fail call a's hold was accepted after row 8 began", slices.Concat(setUp, lateOK, resume), rows(14, 32, 40), nil},
		{"a capture from after the set-up", "void call a's sip invite", slices.Concat(hold, resume), covers(12, 400), nil},
		{"a capture that ended before the resume", "void call a's sip invite 3, with a hole in the capture or not sent by ua-a", slices.Concat(setUp, hold), covers(5, 20), nil},
		{"a capture that ended before row 10", "void the bridge capture does not cover", slices.Concat(setUp, hold, resume), covers(5, 35), nil},
		{"the UAs' pause a minute later", "void ua-b's pause from", slices.Concat(setUp, hold, resume), nil, func(t *testing.T, ua string) {
			for _, f := range []string{"a-caller", "a-callee"} {
				later := regexp.MustCompile(`(?m)^\S+`).ReplaceAllStringFunc(packets(400), func(s string) string {
					sent, _ := time.Parse(time.RFC3339Nano, s)
					return sent.Add(time.Minute).Format(time.RFC3339Nano)
				})
				labfake.WriteFiles(t, map[string]string{filepath.Join(ua, f, "rtp-out.tsv"): later})
			}
		}},
		{"a pause that began before the hold", "void ua-b's pause from", slices.Concat(setUp, hold, resume), nil, lacks(20, 100)},
		{"a pause that ended after the resume", "void ua-b's pause from", slices.Concat(setUp, hold, resume), nil, lacks(100, 200)},
		{"a shorter pause first", "holds", slices.Concat(setUp, hold, resume), nil, func(t *testing.T, ua string) {
			lines := strings.SplitAfter(packets(400), "\n")
			for i := range 50 { // sent 0.5 s early
				sent, rest, _ := strings.Cut(lines[i], "\t")
				s, _ := time.Parse(time.RFC3339Nano, sent)
				lines[i] = s.Add(-500*time.Millisecond).Format(time.RFC3339Nano) + "\t" + rest
			}
			for _, f := range []string{"a-caller", "a-callee"} {
				labfake.WriteFiles(t, map[string]string{filepath.Join(ua, f, "rtp-out.tsv"): strings.Join(lines, "")})
			}
		}},
		{"half of ua-a's recording", "void ua-a in call a has a recording of 32000 samples", slices.Concat(setUp, hold, resume), nil, func(t *testing.T, ua string) {
			writeWAV(t, filepath.Join(ua, "a-caller"), spoken("b")[:32000])
		}},
		{"no ACK of ua-a for the resume", "void call a's sip invite 3, with a hole in the capture or not sent by ua-a: no ACK", slices.Concat(setUp, hold, resume[:4]), nil, nil},
		{"the resume's ACK not sent on", "fail call a's sip invite 3: no ACK", slices.Concat(setUp, hold, resume[:5]), nil, nil},
		{"another port of ua-a after the resume", "fail an SDP of call a from 10.77.0.21:5060 to 10.77.0.10:5060 names 10.77.0.21:4002",
			slices.Concat(setUp, hold, invite(33, 3, "sendrecv", 4002)), nil, nil},
		{"no resume, kernel drops", "void call a's sip invite 3, with a hole in the capture or not sent by ua-a", slices.Concat(setUp, hold), drops, nil},
		{"kernel drops", "void the bridge capture's tcpdump exited 0, signaled true, with kernel drops 2", slices.Concat(setUp, hold, resume), drops, nil},
		{"a BYE before row 10, kernel drops", "fail call a had a BYE", slices.Concat(setUp, hold, resume, []capture.UDP{bye(39)}), drops, nil},
		{"no Call-ID", "void call a's resume is not judged: call a has no Call-ID", nil, map[string]string{"ua/a-caller/steps.jsonl": ""}, nil},
		{"no row 10", "void steps.txt has no row 8", nil, map[string]string{"steps.txt": at(10).Format(time.RFC3339Nano) + " row 2\n"}, nil},
		{"ua-b hears nothing for 1 s after it", "fail ua-b after the resume: acceptance-limit/p-percent", slices.Concat(setUp, hold, resume), nil, silence},
		{"3 s of audio after it", "void ua-a after the resume: observation-requirement/coverage", slices.Concat(setUp, hold, resume), nil, func(t *testing.T, ua string) {
			writeCall(t, filepath.Dir(ua), "a", 250)
		}},
		{"no pause", "void ua-b sent without a pause for the hold", slices.Concat(setUp, hold, resume), nil, func(t *testing.T, ua string) {
			writeCall(t, filepath.Dir(ua), "a", 100)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := rows(14, 32, 40)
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
	stillFails(t, func() string {
		files := rows(14, 32, 40)
		files["ua/a-caller/steps.jsonl"] = `{"id": "invite", "callID": "call-a"}` + "\n"
		return crosstalkRun(t, slices.Concat(threeCalls(), setUp, hold, resume, []capture.UDP{bye(39)}), files)
	}, func(dir string) (g1.Observation, error) { return ResumeAudio(dir, "main") },
		"capture/bridge.json", "labcap.exit", "steps.txt", "ua/a-caller/recv.wav", "ua/a-callee/rtp-out.tsv")
	lackingFiles(t, func() string {
		files := rows(14, 32, 40)
		files["ua/a-caller/steps.jsonl"] = `{"id": "invite", "callID": "call-a"}` + "\n"
		return crosstalkRun(t, slices.Concat(threeCalls(), setUp, hold, resume), files)
	}, func(dir string) (g1.Observation, error) { return ResumeAudio(dir, "main") },
		"capture/bridge.pcap", "steps.txt", "ua/a-caller/steps.jsonl", "ua/a-caller/rtp-in.tsv", "ua/a-callee/rtp-out.tsv", "ua/a-callee/recv.wav")
}
