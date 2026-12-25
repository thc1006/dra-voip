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

package g3

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// moved is dra-voip-node's event line of block b1 going from one state to
// another at second s.
func moved(s int, from, to string) string {
	return fmt.Sprintf(`dravoip-event {"seq":%d,"realtime":%d,"kind":"block-state","data":{"block":"b1","from":%q,"to":%q}}`+"\n", s, s*1e9, from, to)
}

// writeF04 writes the files of a run of f04.sh in which b1 cooled from
// 100 s, the injector sent from 105 s and the counter went from 3 to
// after, with the node's later events of b1 in log.
func writeF04(t *testing.T, after, log string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"claim-1.json":          `{"status":{"allocation":{"devices":{"results":[{"device":"b1","pool":"w"}]}}}}`,
		"blockquarantines.json": `{"items":[{"spec":{"node":"w","block":"b1","reason":"CoolingInbound"}}]}`,
		"counter-before.txt":    "3\n",
		"counter-after.txt":     after + "\n",
		"injector.txt":          "sent 1 160 105000000000\nsent 2 320 105020000000\n",
		"summary/node-w.log":    moved(100, "Cleaning", "Cooling") + log,
	}
	if err := os.Mkdir(filepath.Join(dir, "summary"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestF04(t *testing.T) {
	tests := []struct {
		name, after, log string
		want             runjson.JudgmentResult
	}{
		{name: "quarantined", after: "103", log: moved(131, "Cooling", "Quarantined"), want: "holds"},
		{name: "offered again", after: "103", log: moved(131, "Cooling", "Available"), want: "fail"},
		{name: "not counted", after: "3", log: moved(131, "Cooling", "Quarantined"), want: "void"},
		{name: "left Cooling before the injection", after: "103", log: moved(104, "Cooling", "Quarantined"), want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := F04(writeF04(t, tt.after, tt.log))
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != 1 || obs[0].Result != tt.want {
				t.Errorf("F04() = %+v, want one observation that %s", obs, tt.want)
			}
		})
	}
}

// A block that the record leaves Cooling from 100 s fails the run only when
// the slice showed it Available before the record was read, or Cooling a
// minute after 100 s.
func TestF04StillCooling(t *testing.T) {
	for _, tt := range []struct {
		name, state, record string
		want                runjson.JudgmentResult
	}{
		{"Cooling for a minute", "Cooling 160000000000 160000000001", "170000000000", "fail"},
		{"Cooling for less", "Cooling 159999999999 161000000000", "170000000000", "void"},
		{"Available, then the record", "Available 131000000000 131500000000", "131500000001", "fail"},
		{"the record first", "Available 131000000000 131500000000", "130000000000", "void"},
		{"the record during the slice's read", "Available 131000000000 131500000000", "131400000000", "void"},
		{"no time of the record", "Available 131000000000 131500000000", "", "void"},
		{"no end of the slice's read", "Available 131000000000", "170000000000", "void"},
		{"no time of the slice", "Available", "170000000000", "void"},
		{"Available before Cooling", "Available 99000000000 99500000000", "170000000000", "void"},
		{"Quarantined", "Quarantined 131000000000 131500000000", "170000000000", "void"},
		{"no state", "", "170000000000", "void"},
	} {
		dir := writeF04(t, "103", "")
		for f, s := range map[string]string{"last-state.txt": tt.state, "record-read.txt": tt.record} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := F04(dir)
		if err != nil || len(obs) != 1 || obs[0].Kind != "cooling-inbound" || obs[0].Result != tt.want {
			t.Errorf("%s: F04() = %+v, %v; want cooling-inbound that %s", tt.name, obs, err, tt.want)
		}
	}
	if obs, err := F04(writeF04(t, "103", "")); err != nil || len(obs) != 1 || obs[0].Result != "void" {
		t.Errorf("F04() without the files = %+v, %v; want void", obs, err)
	}
}

func TestF04Files(t *testing.T) {
	tests := []struct {
		name, file, content string
		remove              bool
		want                string
	}{
		{name: "no counter after", file: "counter-after.txt", remove: true, want: "no such file or directory"},
		{name: "a counter that is no number", file: "counter-before.txt", content: "packets\n", want: "counter-before.txt"},
		{name: "nothing sent", file: "injector.txt", content: "", want: "no packet sent"},
		{name: "no device", file: "claim-1.json", content: `{"status":{}}`, want: "not one allocated device"},
		{name: "no result", file: "claim-1.json", content: `{"status":{"allocation":{"devices":{"results":[]}}}}`, want: "not one allocated device"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeF04(t, "103", moved(131, "Cooling", "Quarantined"))
			f := filepath.Join(dir, tt.file)
			err := os.WriteFile(f, []byte(tt.content), 0o644)
			if tt.remove {
				err = os.Remove(f)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = F04(dir)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("F04() = %v, want an error about %q", err, tt.want)
			}
		})
	}
}
