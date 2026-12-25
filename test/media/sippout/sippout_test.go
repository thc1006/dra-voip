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

package sippout

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T, name string) *bytes.Reader {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(b)
}

// The files come from test/e2e/g2/load/load_test.sh's run with probes.
func TestReadStat(t *testing.T) {
	rows, err := ReadStat(open(t, "stat.csv"))
	if err != nil {
		t.Fatal(err)
	}
	var got []Stat
	for _, r := range rows {
		got = append(got, Stat{Outgoing: r.Outgoing, Current: r.Current, Successful: r.Successful, Failed: r.Failed})
	}
	want := []Stat{{}, {Outgoing: 3, Current: 3}, {Outgoing: 1, Current: 1, Successful: 3}, {Successful: 4}, {Successful: 4}}
	if !slices.Equal(got, want) {
		t.Errorf("rows %+v, want %+v", got, want)
	}
	if at := time.UnixMicro(1797730467476019); !rows[1].At.Equal(at) {
		t.Errorf("second row at %v, want %v", rows[1].At, at)
	}
}

// stat-failed.csv is a run where the UAS answered 2 calls of 5; the
// other 3 failed a second apart.
func TestReadStatFailed(t *testing.T) {
	rows, err := ReadStat(open(t, "stat-failed.csv"))
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, r := range rows[len(rows)-4:] {
		got = append(got, r.Failed)
	}
	if want := []int{1, 2, 3, 3}; !slices.Equal(got, want) || rows[len(rows)-1].Successful != 2 {
		t.Errorf("failed calls of the last rows %v, successful %d; want %v and 2", got, rows[len(rows)-1].Successful, want)
	}
}

// rtt-window.csv is a run with 500 ms windows. Its row of call 2 at
// 2505 ms was edited to counts that a loopback run does not give.
func TestReadRTTWindow(t *testing.T) {
	rows, err := ReadRTT(open(t, "rtt-window.csv"))
	if err != nil {
		t.Fatal(err)
	}
	want := RTT{Call: 2, Window: 500 * time.Millisecond, Sent: 25, Matched: 20, Duplicates: 1, Late: 2, Missing: 3,
		Avg: 1066 * time.Microsecond, Max: 1322 * time.Microsecond, Tag: 1359973472696008708}
	if len(rows) != 10 || rows[7] != want {
		t.Errorf("%d rows, the eighth %+v; want 10 and %+v", len(rows), rows[7], want)
	}
}

func TestReadRTT(t *testing.T) {
	rows, err := ReadRTT(open(t, "rtt.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("%d rows, want 4", len(rows))
	}
	want := RTT{Call: 3, Sent: 52, Matched: 52, Avg: 1541 * time.Microsecond, Max: 2240 * time.Microsecond, Tag: 14478897301042495494}
	if rows[2] != want {
		t.Errorf("third row %+v, want %+v", rows[2], want)
	}
}

// The rows before a line that was cut or is short still count.
func TestReadRTTCut(t *testing.T) {
	const whole = "call;window_ms;sent;matched;avg_ms;max_ms;duplicates;late;missing;tag\n1;0;50;0;0;0;0;0;50;1\n"
	for _, last := range []string{"2;0;50", "2;0;50\n"} {
		rows, err := ReadRTT(strings.NewReader(whole + last))
		if err == nil || len(rows) != 1 || rows[0].Missing != 50 {
			t.Errorf("ReadRTT() with the last line %q = %+v, %v; want the row before it and an error", last, rows, err)
		}
	}
}

func TestReadTags(t *testing.T) {
	rows, err := ReadTags(open(t, "tags.csv"))
	if err != nil {
		t.Fatal(err)
	}
	want := Tag{Tag: 14478897301042495490, Packets: 51, CallID: "loadtest-media-1@127.0.0.1"}
	if len(rows) != 4 || rows[0] != want {
		t.Errorf("rows %+v, want 4 starting with %+v", rows, want)
	}
}

func TestReadBad(t *testing.T) {
	tags := func(in string) error { _, err := ReadTags(strings.NewReader(in)); return err }
	stat := func(in string) error { _, err := ReadStat(strings.NewReader(in)); return err }
	const statHeader = "CurrentTime;OutgoingCall(P);CurrentCall;SuccessfulCall(C);FailedCall(C)\n"
	for _, tc := range []struct {
		name     string
		read     func(string) error
		in, want string
	}{
		{"no column", tags, "date_ms;call;stream;tag;packets\n1;1;audio;5;51\n", `no column "call_id"`},
		{"not a number", tags, "date_ms;call;stream;tag;packets;call_id\n1;1;audio;x;51;c\n", `row 2: tag "x"`},
		{"empty", tags, "", "no header"},
		{"short row", tags, "date_ms;call;stream;tag;packets;call_id\n1;1;audio;5;51\n", "row 2: no call_id"},
		{"cut short", tags, "date_ms;call;stream;tag;packets;call_id\n1;1;audio;5;51;c", "no newline"},
		{"bad time", stat, statHeader + "2026-12-20\t01:34:27.476019\t1797730467.x;1;1;0;0\n", "row 2: CurrentTime"},
	} {
		if err := tc.read(tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one with %q", tc.name, err, tc.want)
		}
	}
}
