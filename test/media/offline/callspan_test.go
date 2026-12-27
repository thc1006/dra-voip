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

package offline

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// TestAnalyzeOpenCall judges ua-a's media toward ua-b in a call of 6 s
// whose capture may lack the ACK. What needs the start of the call is void;
// RTP at a wrong address's UA and a tone that should not be there still
// fail.
func TestAnalyzeOpenCall(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	m01 := baseline.Item{CaseID: "M01", Declared: "pass"}
	wrongIP := baseline.Item{CaseID: "M20", Variant: "wrong-advertised-ip", Declared: "negative"}
	const input = " void observation-requirement/input"
	const gaps = "capture-completeness void observation-requirement/capture-continuity"
	const short = "pass fail acceptance-limit/p-percent"
	void := []string{gaps, "pass" + input, "own-frequency" + input, "crosstalk" + input}
	echo := []string{gaps, short, "own-frequency fail content/own-frequency", "crosstalk" + input}
	leak := []string{"negative-arrival fail acceptance-limit/d-dir", "negative-audio fail content/negative-audio"}
	for _, tc := range []struct {
		name  string
		item  baseline.Item
		hears string // whose tone ua-b gets
		lacks string
		// The recording is silent from and to these seconds.
		silent [2]int
		want   []string
	}{
		{"M01", m01, "ua-a", "", [2]int{}, []string{"pass holds", "own-frequency holds", "crosstalk holds"}},
		{"M01, no ACK", m01, "ua-a", "ACK", [2]int{}, void},
		{"silent from 3 s", m01, "ua-a", "", [2]int{3, 7}, []string{short, "own-frequency holds", "crosstalk holds"}},
		{"silent from 3 s, no ACK", m01, "ua-a", "ACK", [2]int{3, 7}, []string{gaps, short, "own-frequency" + input, "crosstalk" + input}},
		{"silent up to 3 s", m01, "ua-a", "", [2]int{0, 3}, []string{short, "own-frequency holds", "crosstalk holds"}},
		{"silent up to 3 s, no ACK", m01, "ua-a", "ACK", [2]int{0, 3}, void},
		{"echo", m01, "ua-b", "", [2]int{}, []string{short, "own-frequency fail content/own-frequency", "crosstalk holds"}},
		{"echo, no ACK", m01, "ua-b", "ACK", [2]int{}, echo},
		{"wrong address", wrongIP, "", "", [2]int{}, []string{"negative-arrival holds", "negative-audio" + input, "sender-evidence holds"}},
		{"wrong address, no ACK", wrongIP, "", "ACK", [2]int{}, []string{"negative-audio" + input, "sender-evidence" + input, gaps}},
		{"leak", wrongIP, "ua-a", "", [2]int{}, append(slices.Clone(leak), "sender-evidence holds")},
		{"leak, no ACK", wrongIP, "ua-a", "ACK", [2]int{}, append(slices.Clone(leak), "sender-evidence"+input, gaps)},
	} {
		in := openCall(t, p, tc.hears, tc.lacks)
		if tc.silent != [2]int{} {
			name := filepath.Join(in.Dir, "ua-b", "out", "rec.wav")
			_, s, err := wav.Read(name)
			if err != nil {
				t.Fatal(err)
			}
			clear(s[tc.silent[0]*8000 : min(tc.silent[1]*8000, len(s))])
			if err := wav.Write(name, 8000, s); err != nil {
				t.Fatal(err)
			}
		}
		in.Oracle, in.Item = p, tc.item
		res, err := Analyze(in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, j := range res.Analysis.Judgments {
			if j.Direction.To != "ua-b" || !slices.Contains([]judge.Kind{judge.Pass, judge.OwnFrequency, judge.Crosstalk,
				judge.NegativeArrival, judge.NegativeAudio, judge.SenderEvidence, judge.CaptureCompleteness}, j.Kind) {
				continue
			}
			s := fmt.Sprintf("%s %s", j.Kind, j.Result)
			if len(j.Reasons) > 0 {
				s += " " + string(judge.KeyOf(j.Reasons[0]))
			}
			got = append(got, s)
			if j.Result == judge.Fail && (j.EvidenceFrom.IsZero() || j.EvidenceTo.Before(j.EvidenceFrom)) {
				t.Errorf("%s: %s fails on evidence from %v to %v", tc.name, j.Kind, j.EvidenceFrom, j.EvidenceTo)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: judgments %q, want %q", tc.name, got, tc.want)
		}
		if tc.lacks != "" && res.Outcome.Holds {
			t.Errorf("%s: the item holds", tc.name)
		}
	}
}

// openCall writes the run directory of a G0b call without the SIP request
// lacks. ua-a sends its tone all through; ua-b gets and records the tone of
// the UA hears, or gets nothing.
func openCall(t *testing.T, p oracle.Params, hears, lacks string) Input {
	t.Helper()
	run, pcaps, udps := portBlockG0b(t)
	run.CaseID, run.Variant, run.Injections, run.Outcome.Declared = "M01", "", nil, "pass"
	run.Events.FaultInjections = 0
	c, h := run.Captures[0], run.CaptureHealth[0]
	if lacks == "ACK" {
		h.Ready.ConnectAt = nil
	}
	run.CaptureHealth[0] = h
	for _, id := range []runjson.ID{"tap-ua-1", "tap-ua-2", "tap-worker-a"} {
		c.ID, h.Capture = id, id
		run.Captures, run.CaptureHealth = append(run.Captures, c), append(run.CaptureHealth, h)
	}
	const ack = 1100 * time.Millisecond
	sip := udps["tap-cp"]
	start := sip[0].At.Add(ack)
	if lacks != "ACK" {
		udps["tap-cp"] = append(udps["tap-cp"], inDialog(sip, "ACK", "1 ACK", ack))
	}
	udps["tap-cp"] = append(udps["tap-cp"], inDialog(sip, "BYE", "2 BYE", ack+6*time.Second))
	stream := func(ua string, like capture.UDP) (heard, []capture.UDP) {
		spec, err := g0a.PlaySpec(topology.G0b(), ua, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}, run.Seed.Value, g0a.OracleTone(p))
		if err != nil {
			t.Fatal(err)
		}
		spec.Seconds = 6
		h := played(p, spec)
		var out []capture.UDP
		for _, k := range h.recv.Pkts {
			rtp := binary.BigEndian.AppendUint16([]byte{0x80, 0}, k.Seq)
			rtp = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(rtp, k.TS), 7)
			out = append(out, capture.UDP{At: start.Add(k.At.Sub(t0)), Src: like.Src, Dst: like.Dst, Payload: append(rtp, k.Payload...)})
		}
		return h, out
	}
	sent, got := udps["tap-ua-1"][0], udps["tap-ua-2"][0]
	_, udps["tap-ua-1"] = stream("ua-a", sent)
	udps["tap-ua-2"], udps["tap-worker-a"] = nil, nil
	if hears == "" {
		return g0bRunDir(t, run, pcaps, udps)
	}
	rec, pkts := stream(hears, got)
	udps["tap-ua-2"] = pkts
	in := g0bRunDir(t, run, pcaps, udps)
	var polls strings.Builder
	for _, r := range rec.reads[1:] {
		at := start.UnixNano() - t0.UnixNano()
		fmt.Fprintf(&polls, "%d %d %d\n", r.Start+at, r.End+at, r.Size)
	}
	log := fmt.Sprintf("%s %22s  .Port 5 (sip:ua-a@10.77.0.21) stop transmitting to port 2 (%s)\n",
		start.Add(6*time.Second).UTC().Format("15:04:05.000"), "conf_thread.c", g0a.RecFile)
	out := filepath.Join(in.Dir, "ua-b", "out")
	if err := errors.Join(os.MkdirAll(out, 0o755), wav.Write(filepath.Join(out, "rec.wav"), 8000, rec.wav),
		os.WriteFile(filepath.Join(out, "wavpoll.txt"), []byte(polls.String()), 0o644),
		os.WriteFile(filepath.Join(out, "pjsua.log"), []byte(log), 0o644)); err != nil {
		t.Fatal(err)
	}
	return in
}
