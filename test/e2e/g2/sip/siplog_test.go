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

package sip

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadSIPLog(t *testing.T) {
	ls, err := ReadSIPLog(filepath.Join("testdata", "m13", "ua-a", "sip.log"))
	want := SIPLine{At: time.Date(2026, 12, 19, 4, 0, 10, 89601000, time.UTC), Start: "SIP/2.0 488 Not Acceptable Here",
		Status: 488, CSeq: 2, Method: "INVITE"}
	if err != nil || len(ls) != 13 || ls[6] != want || !ls[0].Sent || ls[0].Status != 0 || ls[0].Method != "INVITE" ||
		ls[1].Start != "SIP/2.0 100 trying -- your call is important to us" {
		t.Fatalf("got %d lines, the seventh %+v, the first two %+v, error %v; want 13 and %+v", len(ls), ls[6], ls[:min(2, len(ls))], err, want)
	}
	for _, bad := range []string{
		"2026-12-19T04:00:00Z send BY\n1 lines lost",
		"2026-12-19T04:00:00Z sent BYE sip:ua-b@10.77.0.10 SIP/2.0 (4 BYE)",
		"2026-12-19T04:00:00Z send BYE sip:ua-b@10.77.0.10 SIP/2.0",
		"2026-12-19T04:00:00Z send BYE sip:ua-b@10.77.0.10 SIP/2.0 (BYE)",
		"2026-12-19T04:00:00Z recv SIP/2.0 2xx OK (4 BYE)",
		"04:00:00 send BYE sip:ua-b@10.77.0.10 SIP/2.0 (4 BYE)",
		"2 lines lost", // sipua's own
	} {
		path := filepath.Join(t.TempDir(), "sip.log")
		if err := os.WriteFile(path, []byte(bad+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSIPLog(path); err == nil {
			t.Errorf("ReadSIPLog of %q: got no error", bad)
		}
		good := "2026-12-19T04:00:00Z send BYE sip:ua-b@10.77.0.10 SIP/2.0 (4 BYE)\n"
		if err := os.WriteFile(path, []byte(good+bad+"\n"+good), 0o644); err != nil {
			t.Fatal(err)
		}
		want := 1
		if bad == "2 lines lost" {
			want = 2
		}
		if ls, _ := ReadSIPLog(path); len(ls) != 2 || ls[0].Missing != 0 || ls[1].Missing != want {
			t.Errorf("%q between two good lines: got %+v, want %d missing above the second", bad, ls, want)
		}
	}
}
