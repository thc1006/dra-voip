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
	for _, tc := range []struct {
		name, in, want string
	}{
		{"no column", "date_ms;call;stream;tag;packets\n1;1;audio;5;51\n", `no column "call_id"`},
		{"not a number", "date_ms;call;stream;tag;packets;call_id\n1;1;audio;x;51;c\n", `row 2: tag "x"`},
		{"empty", "", "no header"},
	} {
		_, err := ReadTags(strings.NewReader(tc.in))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one with %q", tc.name, err, tc.want)
		}
	}
}
