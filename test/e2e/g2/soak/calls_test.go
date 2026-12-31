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

package soak

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// sipLine is a message in a pjsua log at second s after noon.
func sipLine(s int, dir, start, cseq string) string {
	return fmt.Sprintf("12:00:%02d.000 %22s  %s 200 bytes msg:\n%s\r\nCall-ID: c1\r\nCSeq: %s\r\nFrom: <sip:ua-a@192.0.2.221>;tag=f\r\n"+
		"To: <sip:ua-b@192.0.2.222>\r\nContent-Length: 0\r\n\r\n\n--end msg--\n", s, "pjsua_core.c", dir, start, cseq)
}

// started is a line of a pjsua log whose recording starts at 12:00:02, and
// answered is one of a callee that sends its 200 then.
var (
	started  = fmt.Sprintf("12:00:01.980 %22s  Resetting jitter buffer in stream playback start\n", "strm0x7f00")
	answered = started + sipLine(2, "TX", "SIP/2.0 200 OK", "1 INVITE")
)

const invite, bye = "INVITE sip:ua-b@192.0.2.222 SIP/2.0", "BYE sip:ua-b@192.0.2.222 SIP/2.0"

// journalOf is the sealed journal of epoch, in which command follows the
// offer of call c1; without a command it has no call.
func journalOf(t *testing.T, epoch, command string) string {
	t.Helper()
	records := []journal.Record{{Kind: journal.Request, ID: "1", CallID: "c1", Result: "offer"}, {Kind: journal.Reply, ID: "1", CallID: "c1", Result: "ok"},
		{Kind: journal.Request, ID: "2", CallID: "c1", Result: command}, {Kind: journal.Reply, ID: "2", CallID: "c1", Result: "ok"}}
	if command == "" {
		records = nil
	}
	return sealed(t, epoch, records)
}

// refused is an offer of call c1 that the relay refused, and tried one with
// an unknown outcome, whose delete the gate sends itself, without an ID.
// Kamailio tries another set.
var (
	refused = []journal.Record{{Kind: journal.Request, ID: "1", CallID: "c1", Result: "offer"}, {Kind: journal.Reply, ID: "1", CallID: "c1", Result: "error"},
		{Kind: journal.Request, ID: "2", CallID: "c1", Result: "delete"}, {Kind: journal.Reply, ID: "2", CallID: "c1", Result: "ok"}}
	tried = []journal.Record{{Kind: journal.Request, ID: "1", CallID: "c1", Result: "offer"}, {Kind: journal.Unknown, ID: "1", CallID: "c1"},
		{Kind: journal.Reply, ID: "1", CallID: "c1", Result: "ok"}, {Kind: journal.TombstoneSet, ID: "1", CallID: "c1"},
		{Kind: journal.Request, CallID: "c1", Result: "delete"}, {Kind: journal.Reply, CallID: "c1", Result: "ok"},
		{Kind: journal.TombstoneClear, CallID: "c1"}}
)

// sealed is the journal of epoch with records and its seal.
func sealed(t *testing.T, epoch string, records []journal.Record) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ng.journal")
	j, err := journal.Create(file, 1<<16)
	if err == nil {
		err = j.Reserve(len(records))
	}
	for _, r := range records {
		if err == nil {
			err = j.Append(r)
		}
	}
	if err == nil {
		_, err = j.Seal(epoch)
	}
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// recording is heard s of the tone of G0a's UA of and then silent s without.
func recording(t *testing.T, of, heard, silent int) string {
	t.Helper()
	return wavOf(t, append(tone.Sine(tone.Frequencies[topology.G0a().UAs[of].Tone], g0a.ToneAmplitude, 0, 8000, heard*8000), make([]int16, silent*8000)...))
}

func wavOf(t *testing.T, s []int16) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "rec.wav")
	if err := wav.Write(file, 8000, s); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func callFiles(t *testing.T, f files) {
	f["calls/001/call.json"] = `{"caller":"ua-a","callee":"ua-b","seconds":4,"settled":true,"fault":"start","exit":0}`
	f["calls/001/ua-a/out/pjsua.log"] = sipLine(1, "TX", invite, "1 INVITE") + started + sipLine(2, "RX", "SIP/2.0 200 OK", "1 INVITE") + sipLine(6, "TX", bye, "2 BYE")
	f["calls/001/ua-b/out/pjsua.log"] = answered + sipLine(6, "RX", bye, "2 BYE")
	f["calls/002/call.json"] = `{"caller":"ua-a","callee":"ua-b","seconds":4,"settled":false,"fault":"node-drain","exit":1}`
	f["calls/002/ua-a/out/pjsua.log"] = sipLine(1, "TX", invite, "1 INVITE") + sipLine(2, "RX", "SIP/2.0 503 Service Unavailable", "1 INVITE")
	f["calls/001/ua-a/out/rec.wav"], f["calls/001/ua-b/out/rec.wav"] = recording(t, 1, 4, 0), recording(t, 0, 4, 0)
	f["placed.txt"] = "2\n"
	f["relays/u1.journal"], f["relays/u2.journal"] = journalOf(t, "e-u1", "delete"), journalOf(t, "e-u2", "")
}

func TestCalls(t *testing.T) {
	for _, tc := range []runCase{
		{name: "a settled call refused", change: replace("calls/002/call.json", "false", "true"),
			kind: "soak-calls", result: "fail", want: "call 002 got status 503 while no fault was open"},
		{name: "a call without an answer", change: replace("calls/002/ua-a/out/pjsua.log", "RX", "TX"),
			kind: "soak-calls", result: "fail", want: `call 002 got no final answer during "node-drain"`},
		{name: "a call without an answer from a restarting Kamailio", change: func(f files) {
			f["calls/002/ua-a/out/pjsua.log"] = strings.Replace(f["calls/002/ua-a/out/pjsua.log"], "RX", "TX", 1)
			f["calls/002/call.json"] = strings.Replace(f["calls/002/call.json"], "node-drain", "kamailio-restart", 1)
		}},
		{name: "an answered call cut short", change: replace("calls/001/call.json", `"seconds":4`, `"seconds":9`),
			kind: "soak-calls", result: "fail", want: "call 001, placed during \"start\", was answered but: ua-a does not hear ua-b: recorded 4s"},
		{name: "an answered call that did not end", change: replace("calls/001/call.json", `"exit":0`, `"exit":1`),
			kind: "soak-calls", result: "fail", want: "did not end as it should"},
		{name: "media lost before a late BYE", change: func(f files) {
			f["calls/001/ua-b/out/pjsua.log"] = answered + sipLine(12, "RX", bye, "2 BYE")
			f["calls/001/ua-b/out/rec.wav"] = recording(t, 0, 2, 8)
		}, kind: "soak-calls", result: "fail", want: `call 001, placed during "start", lost media: ua-b does not hear ua-a`},
		{name: "a BYE that comes late", change: func(f files) {
			f["calls/001/ua-b/out/pjsua.log"] = answered + sipLine(12, "RX", bye, "2 BYE")
			f["calls/001/ua-b/out/rec.wav"] = recording(t, 0, 4, 6)
		}},
		{name: "a callee that gets no BYE", change: func(f files) {
			f["calls/001/ua-b/out/pjsua.log"] = answered
			f["calls/001/ua-b/out/rec.wav"] = recording(t, 0, 4, 6)
		}, kind: "soak-calls", result: "fail", want: "its callee did not learn of its end: no BYE got"},
		{name: "a callee that hears itself before a late BYE", change: func(f files) {
			f["calls/001/ua-b/out/pjsua.log"] = answered + sipLine(12, "RX", bye, "2 BYE")
			f["calls/001/ua-b/out/rec.wav"] = recording(t, 1, 4, 6)
		}, kind: "soak-calls", result: "fail", want: "ua-b does not hear ua-a"},
		{name: "a call that ended early", change: func(f files) {
			f["calls/001/ua-a/out/pjsua.log"] = strings.Replace(f["calls/001/ua-a/out/pjsua.log"], "12:00:06.000", "12:00:03.500", 1)
		}, kind: "soak-calls", result: "fail", want: "ua-a does not hear ua-b: recorded 1.5s of a 4s call"},
		{name: "a caller that did not hang up", change: replace("calls/001/ua-a/out/pjsua.log", "BYE sip:", "INFO sip:"),
			kind: "soak-calls", result: "fail", want: "its caller did not hang up: no BYE sent"},
		{name: "a recording without its start", change: remove("calls/001/ua-b/out/pjsua.log"), kind: "soak-calls", result: "void", want: "no recording"},
		{name: "a callee's log without its answer", change: replace("calls/001/ua-b/out/pjsua.log", "200 OK", "180 Ringing"),
			kind: "soak-calls", result: "void", want: "ua-b: no 200 to an INVITE"},
		{name: "a call past the relays", change: func(f files) {
			f["calls/001/ua-a/out/pjsua.log"] = strings.ReplaceAll(f["calls/001/ua-a/out/pjsua.log"], "Call-ID: c1", "Call-ID: c9")
		}, kind: "soak-calls", result: "fail", want: "was answered, and 0 relays carried it"},
		{name: "a call through two relays", change: func(f files) {
			f["relays/u2.journal"], f["relays/u2.log"] = journalOf(t, "e-u2", "delete"), strings.Replace(f["relays/u2.log"], "seq=1", "seq=5", 1)
		}, kind: "soak-calls", result: "fail", want: "was answered, and 2 relays carried it"},
		{name: "a call that another relay refused", change: func(f files) {
			f["relays/u2.journal"], f["relays/u2.log"] = sealed(t, "e-u2", refused), strings.Replace(f["relays/u2.log"], "seq=1", "seq=5", 1)
		}},
		{name: "a call that another relay gave up", change: func(f files) {
			f["relays/u2.journal"], f["relays/u2.log"] = sealed(t, "e-u2", tried), strings.Replace(f["relays/u2.log"], "seq=1", "seq=8", 1)
		}},
		{name: "a carrier's journal missing", change: remove("relays/u1.journal"), kind: "soak-calls soak-drains", result: "void", want: "journal"},
		{name: "a call without a directory", change: func(f files) {
			maps.DeleteFunc(f, func(name, _ string) bool { return strings.HasPrefix(name, "calls/001/") })
		}, kind: "soak-calls", result: "void", want: "2 calls were placed, and 1 have a directory"},
		{name: "a recording missing", change: remove("calls/001/ua-b/out/rec.wav"), kind: "soak-calls", result: "void", want: "no recording"},
		{name: "a caller's log missing", change: remove("calls/002/ua-a/out/pjsua.log"), kind: "soak-calls", result: "void", want: "call 002"},
	} {
		t.Run(tc.name, tc.run)
	}
}

func TestLateAnswer(t *testing.T) {
	const late = `call 001, placed during "start", connected late: ua-a got the 200 2s after ua-b sent it`
	for _, tc := range []struct {
		name   string
		second int      // when ua-a gets the 200, sent at second 2
		silent int      // how long ua-b's recording is silent first
		want   []string // the start of each failure
	}{
		{name: "in time", second: 3, silent: 1},
		{name: "late", second: 4, silent: 2, want: []string{late}},
		{name: "late, and media lost after it", second: 4, silent: 4, want: []string{late, `call 001, placed during "start", lost media: ua-b does not hear ua-a`}},
		{name: "in time, and media lost after it", second: 3, silent: 4, want: []string{`call 001, placed during "start", lost media: ua-b does not hear ua-a`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := goodRun(t)
			f["calls/001/call.json"] = strings.Replace(f["calls/001/call.json"], `"seconds":4`, `"seconds":8`, 1)
			f["calls/001/ua-a/out/pjsua.log"] = sipLine(1, "TX", invite, "1 INVITE") + started +
				sipLine(tc.second, "RX", "SIP/2.0 200 OK", "1 INVITE") + sipLine(12, "TX", bye, "2 BYE")
			f["calls/001/ua-b/out/pjsua.log"] = answered + sipLine(12, "RX", bye, "2 BYE")
			heard := tone.Sine(tone.Frequencies[topology.G0a().UAs[0].Tone], g0a.ToneAmplitude, 0, 8000, 10*8000)
			clear(heard[:tc.silent*8000])
			f["calls/001/ua-a/out/rec.wav"], f["calls/001/ua-b/out/rec.wav"] = recording(t, 1, 10, 0), wavOf(t, heard)
			var got findings
			calls(f.write(t), &got)
			if len(got.voids) > 0 || !slices.EqualFunc(got.fails, tc.want, strings.HasPrefix) {
				t.Errorf("calls() fails %q and voids %q, want %q and none", got.fails, got.voids, tc.want)
			}
		})
	}
}

// A log has no dates: its times get the date that puts them within 12 h of
// now, so 12 h from now lies between two dates.
func TestCallTwelveHoursAway(t *testing.T) {
	f := goodRun(t)
	third := time.Now().UTC().Add(12 * time.Hour) // second 3 of the logs, between the 200 and the BYE
	second := regexp.MustCompile(`(?m)^12:00:\d\d`)
	for _, ua := range []string{"ua-a", "ua-b"} {
		name := "calls/001/" + ua + "/out/pjsua.log"
		f[name] = second.ReplaceAllStringFunc(f[name], func(at string) string {
			n, _ := strconv.Atoi(at[len(at)-2:])
			return third.Add(time.Duration(n-3) * time.Second).Format(time.TimeOnly)
		})
	}
	var got findings
	calls(f.write(t), &got)
	if len(got.fails)+len(got.voids) > 0 {
		t.Errorf("calls() fails %q and voids %q, want none", got.fails, got.voids)
	}
}
