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

package ids

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIDsRoundTrip(t *testing.T) {
	const s = "000102030405060708090a0b0c0d0e0f"
	want := [16]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	for _, c := range []struct {
		name  string
		parse func(string) ([16]byte, string, error)
	}{
		{"TxnID", func(s string) ([16]byte, string, error) { id, err := ParseTxnID(s); return id, id.String(), err }},
		{"WriteID", func(s string) ([16]byte, string, error) { id, err := ParseWriteID(s); return id, id.String(), err }},
		{"Nonce", func(s string) ([16]byte, string, error) { id, err := ParseNonce(s); return id, id.String(), err }},
		{"EpochID", func(s string) ([16]byte, string, error) { id, err := ParseEpochID(s); return id, id.String(), err }},
		{"EventID", func(s string) ([16]byte, string, error) { id, err := ParseEventID(s); return id, id.String(), err }},
		{"DBID", func(s string) ([16]byte, string, error) { id, err := ParseDBID(s); return id, id.String(), err }},
	} {
		got, str, err := c.parse(s)
		if err != nil || got != want || str != s {
			t.Errorf("%s: %q parsed to %x, printed %q, error %v", c.name, s, got, str, err)
		}
		for _, bad := range []string{
			"",
			s[:31],
			s + "0",
			strings.ToUpper(s),
			s[:30] + "0g",
			s[:30] + " 0",
		} {
			if _, _, err := c.parse(bad); err == nil || !strings.Contains(err.Error(), c.name) {
				t.Errorf("%s: %q: error %v", c.name, bad, err)
			}
		}
	}
}

func TestWriteIDSeq(t *testing.T) {
	w := WriteID{0, 0, 0, 0, 0, 0, 1, 2, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	if got := w.Seq(); got != 0x0102 {
		t.Errorf("Seq() = %#x, want 0x102", got)
	}
}

func TestIDsAsJSON(t *testing.T) {
	type all struct {
		T TxnID
		W WriteID
		N Nonce
		P EpochID
		E EventID
		D DBID
	}
	in := all{TxnID{1}, WriteID{2}, Nonce{3}, EpochID{4}, EventID{0x0f}, DBID{5}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"E":"0f000000000000000000000000000000"`) {
		t.Errorf("Marshal = %s", b)
	}
	var out all
	if err := json.Unmarshal(b, &out); err != nil || out != in {
		t.Errorf("Unmarshal = %+v, %v", out, err)
	}
	for _, bad := range []string{`{"T":"0F000000000000000000000000000000"}`, `{"W":"00"}`, `{"N":1}`} {
		if err := json.Unmarshal([]byte(bad), &out); err == nil {
			t.Errorf("Unmarshal(%s) succeeded", bad)
		}
	}
}
