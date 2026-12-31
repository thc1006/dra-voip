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

package pjlog_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/pjlog"
)

// line formats a log line as pjsua 2.18 writes it by default: the time,
// the sender right-aligned in 22 columns, a thread switch mark and indent.
func line(clock, sender string, swc byte, indent int, msg string) string {
	return fmt.Sprintf("%s %22s %c%s%s\n", clock, sender, swc, strings.Repeat(".", indent), msg)
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParseLines(t *testing.T) {
	in := line("12:00:01.234", "strm0x7f5710023bb8", '!', 0, "Resetting jitter buffer in stream playback start") +
		line("12:00:01.240", "conf_thread.c", ' ', 2, "Add port 5 (sip:ua-a@10.77.10.21) queued") +
		// pjlib cuts a sender over 22 characters to 22.
		"12:00:01.250 a-sender-name-over-22-  x\n"
	got, err := pjlog.Parse(strings.NewReader(in), utc("2026-12-05T12:00:30Z"))
	if err != nil {
		t.Fatal(err)
	}
	want := []pjlog.Line{
		{At: utc("2026-12-05T12:00:01.234Z"), Sender: "strm0x7f5710023bb8", Text: "Resetting jitter buffer in stream playback start"},
		{At: utc("2026-12-05T12:00:01.240Z"), Sender: "conf_thread.c", Text: "Add port 5 (sip:ua-a@10.77.10.21) queued"},
		{At: utc("2026-12-05T12:00:01.250Z"), Sender: "a-sender-name-over-22-", Text: "x"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if !got[i].At.Equal(want[i].At) || got[i].Sender != want[i].Sender || got[i].Text != want[i].Text {
			t.Errorf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A log is UTC without a date: lines take the date that puts them within
// 12 hours of the reference capture time.
func TestParseMidnight(t *testing.T) {
	for _, c := range []struct {
		ref, clock, want string
	}{
		{"2026-12-05T23:59:59.900Z", "00:00:00.100", "2026-12-06T00:00:00.100Z"},
		{"2026-12-06T00:00:00.100Z", "23:59:59.900", "2026-12-05T23:59:59.900Z"},
		{"2026-12-06T00:00:00.100Z", "00:00:00.050", "2026-12-06T00:00:00.050Z"},
		{"2026-12-05T12:00:00Z", "00:00:00.000", "2026-12-05T00:00:00Z"},
		{"2026-12-05T11:59:59.999Z", "00:00:00.000", "2026-12-05T00:00:00Z"},
		{"2026-12-05T12:00:00.001Z", "00:00:00.000", "2026-12-06T00:00:00Z"},
		{"2026-12-05T11:00:00Z", "23:00:00.000", "2026-12-05T23:00:00Z"},
		{"2026-12-05T10:59:59.999Z", "23:00:00.000", "2026-12-04T23:00:00Z"},
	} {
		got, err := pjlog.Parse(strings.NewReader(line(c.clock, "pjsua_app.c", ' ', 0, "x")), utc(c.ref))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !got[0].At.Equal(utc(c.want)) {
			t.Errorf("ref %s, %s: got %+v, want %s", c.ref, c.clock, got, c.want)
		}
	}
}

// A local reference time reads the log as UTC all the same.
func TestParseLocalRef(t *testing.T) {
	ref := utc("2026-12-05T23:30:00Z").In(time.FixedZone("UTC+8", 8*3600))
	got, err := pjlog.Parse(strings.NewReader(line("23:31:00.000", "pjsua_app.c", ' ', 0, "x")), ref)
	if err != nil {
		t.Fatal(err)
	}
	if want := utc("2026-12-05T23:31:00Z"); len(got) != 1 || !got[0].At.Equal(want) {
		t.Errorf("got %+v, want %v", got, want)
	}
}

func TestParseContinuation(t *testing.T) {
	in := line("12:00:01.000", "pjsua_core.c", ' ', 1, "RX 1081 bytes Request msg INVITE/cseq=28188 from UDP 10.77.10.5:5060:") +
		"INVITE sip:ua-b@10.77.10.22 SIP/2.0\n" +
		"\n" +
		"m=audio 20170 RTP/AVP 0 120\n" +
		"--end msg--\n" +
		line("12:00:01.001", "pjsua_call.c", ' ', 1, "Incoming Request msg INVITE/cseq=28188")
	got, err := pjlog.Parse(strings.NewReader(in), utc("2026-12-05T12:00:30Z"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d lines, want 2: %+v", len(got), got)
	}
	want := "RX 1081 bytes Request msg INVITE/cseq=28188 from UDP 10.77.10.5:5060:\n" +
		"INVITE sip:ua-b@10.77.10.22 SIP/2.0\n\nm=audio 20170 RTP/AVP 0 120\n--end msg--"
	if got[0].Text != want {
		t.Errorf("text = %q, want %q", got[0].Text, want)
	}
	if got[1].Text != "Incoming Request msg INVITE/cseq=28188" {
		t.Errorf("second text = %q", got[1].Text)
	}
}

func TestParseBadTime(t *testing.T) {
	for name, in := range map[string]string{
		"hour 24":            line("24:00:00.000", "pjsua_app.c", ' ', 0, "x"),
		"minute 60":          line("12:60:00.000", "pjsua_app.c", ' ', 0, "x"),
		"second 60":          line("12:00:60.000", "pjsua_app.c", ' ', 0, "x"),
		"short header":       "12:00:01.234 pjsua_app.c x\n",
		"no sender":          line("12:00:01.234", "", ' ', 0, "x"),
		"bad switch mark":    line("12:00:01.234", "pjsua_app.c", '?', 0, "x"),
		"continuation first": "INVITE sip:ua-b@10.77.10.22 SIP/2.0\n",
	} {
		if got, err := pjlog.Parse(strings.NewReader(in), utc("2026-12-05T12:00:30Z")); err == nil {
			t.Errorf("%s: got %+v, want an error", name, got)
		}
	}
}

// The lines before a bad one are kept.
func TestParseKeepsLines(t *testing.T) {
	good := line("12:00:01.234", "pjsua_app.c", ' ', 0, "x")
	if got, err := pjlog.Parse(strings.NewReader(good+"12:00:02.000 cut"), utc("2026-12-05T12:00:30Z")); err == nil || len(got) != 1 || got[0].Text != "x" {
		t.Errorf("got %+v, %v; want the first line and an error", got, err)
	}
}

// A last line cut inside its time is no part of the line before it.
func TestParseCutTime(t *testing.T) {
	const next = "12:00:02.000 "
	good := line("12:00:01.234", "pjsua_app.c", ' ', 0, "x")
	for n := 1; n < len(next); n++ {
		if got, err := pjlog.Parse(strings.NewReader(good+next[:n]), utc("2026-12-05T12:00:30Z")); err == nil || len(got) != 1 || got[0].Text != "x" {
			t.Errorf("cut after %q: got %+v, %v; want the first line and an error", next[:n], got, err)
		}
	}
	for _, more := range []string{"12:0\n", "a=1"} {
		if got, err := pjlog.Parse(strings.NewReader(good+more), utc("2026-12-05T12:00:30Z")); err != nil || len(got) != 1 || got[0].Text != "x\n"+strings.TrimSuffix(more, "\n") {
			t.Errorf("then %q: got %+v, %v; want it in the first line", more, got, err)
		}
	}
}
