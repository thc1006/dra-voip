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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// moved is dra-voip-node's event line of block b1 going from one state to
// another at second s.
func moved(s int, from, to string) string {
	return fmt.Sprintf(`dravoip-event {"seq":%d,"boottime":%d,"realtime":%d,"kind":"block-state","data":{"block":"b1","from":%q,"to":%q}}`+"\n", s, s*1e9, s*1e9, from, to)
}

// writeF04 writes the files of a run of f04.sh in which b1 cooled from
// 100 s, the injector sent from 105 s and the counter went from 3 to
// after, with the node's later events of b1 in log. node-seen.txt has 0,
// and the slice last showed b1 Quarantined, before the record was read.
func writeF04(t *testing.T, after, log string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"claim-1.json":          `{"status":{"allocation":{"devices":{"results":[{"device":"b1","pool":"w"}]}}}}`,
		"blockquarantines.json": `{"kind":"List","items":[{"spec":{"node":"w","block":"b1","reason":"CoolingInbound"}}]}`,
		"counter-before.txt":    "3\n",
		"counter-after.txt":     after + "\n",
		"node-seen.txt":         "0\n",
		"injector.txt":          "sent 1 160 105000000000\nsent 2 320 105020000000\n",
		"summary/node-w.log":    moved(100, "Cleaning", "Cooling") + log,
		"last-state.txt":        "Quarantined 132000000000 132500000000\n",
		"record-read.txt":       "170000000000\n",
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
		{name: "offered again after Quarantined", after: "103", log: moved(131, "Cooling", "Quarantined") + moved(140, "Quarantined", "Available"), want: "fail"},
		{name: "offered again after Quarantined, not counted", after: "3", log: moved(131, "Cooling", "Quarantined") + moved(140, "Quarantined", "Available"), want: "fail"},
		{name: "quarantined, a later relay's end not counted", after: "3",
			log: moved(131, "Cooling", "Available") + moved(140, "Serving", "Quarantined") + moved(150, "Quarantined", "Available"), want: "void"},
		{name: "not counted", after: "3", log: moved(131, "Cooling", "Quarantined"), want: "void"},
		{name: "left Cooling before the injection", after: "103", log: moved(104, "Cooling", "Quarantined"), want: "void"},
		{name: "offered before the injection", after: "103", log: moved(104, "Cooling", "Available"), want: "fail"},
		{name: "offered after 28 s, not counted", after: "3", log: moved(128, "Cooling", "Available"), want: "fail"},
		{name: "offered after 29 s, not counted", after: "3", log: moved(129, "Cooling", "Available"), want: "void"},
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
// the slice showed it Available or in use before the record was read, or
// Cooling a minute after 100 s. One that left Cooling is judged by where it
// went, fails too when the slice last showed it Available or in use, and
// holds only when the slice last showed it Quarantined.
func TestF04StillCooling(t *testing.T) {
	for _, tt := range []struct {
		name, state, record, log string
		want                     runjson.JudgmentResult
	}{
		{"Cooling for a minute", "Cooling 160000000000 160000000001", "170000000000", "", "fail"},
		{"Cooling for less", "Cooling 159999999999 161000000000", "170000000000", "", "void"},
		{"Available, then the record", "Available 131000000000 131500000000", "131500000001", "", "fail"},
		{"Serving, then the record", "Serving 131000000000 131500000000", "170000000000", "", "fail"},
		{"the record first", "Available 131000000000 131500000000", "130000000000", "", "void"},
		{"the record during the slice's read", "Available 131000000000 131500000000", "131400000000", "", "void"},
		{"no time of the record", "Available 131000000000 131500000000", "", "", "void"},
		{"no end of the slice's read", "Available 131000000000", "170000000000", "", "void"},
		{"no time of the slice", "Available", "170000000000", "", "void"},
		{"Available before Cooling", "Available 99000000000 99500000000", "170000000000", "", "void"},
		{"Quarantined", "Quarantined 131000000000 131500000000", "170000000000", "", "void"},
		{"no state", "", "170000000000", "", "void"},
		{"quarantined, the slice Available", "Available 132000000000 132500000000", "170000000000", moved(131, "Cooling", "Quarantined"), "fail"},
		{"quarantined, the slice Prepared", "Prepared 132000000000 132500000000", "170000000000", moved(131, "Cooling", "Quarantined"), "fail"},
		{"quarantined, the slice Available without a time", "Available", "170000000000", moved(131, "Cooling", "Quarantined"), "void"},
		{"quarantined, no state", "", "170000000000", moved(131, "Cooling", "Quarantined"), "void"},
		{"quarantined, the state cut", "Avail", "170000000000", moved(131, "Cooling", "Quarantined"), "void"},
		{"quarantined, the slice too, without a time", "Quarantined", "170000000000", moved(131, "Cooling", "Quarantined"), "void"},
		{"quarantined, the slice too, before Cooling", "Quarantined 99000000000 99500000000", "170000000000", moved(131, "Cooling", "Quarantined"), "void"},
		{"quarantined, the slice Cooling", "Cooling 110000000000 110500000000", "170000000000", moved(131, "Cooling", "Quarantined"), "void"},
		{"another block left Cooling", "Cooling 110000000000 110500000000", "170000000000", strings.Replace(moved(105, "Cooling", "Available"), "b1", "b2", 1), "void"},
		{"quarantined, the slice too", "Quarantined 132000000000 132500000000", "170000000000", moved(131, "Cooling", "Quarantined"), "holds"},
		{"Available, then Cooling again", "Cooling 141000000000 141500000000", "170000000000", moved(131, "Cooling", "Available") + moved(140, "Available", "Cooling"), "fail"},
	} {
		dir := writeF04(t, "103", tt.log)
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
	// A slice that shows the block Available fails a run whose injection was
	// not counted too, and a BlockQuarantine of another node does not count.
	dir := writeF04(t, "3", moved(131, "Cooling", "Quarantined"))
	if err := os.WriteFile(filepath.Join(dir, "last-state.txt"), []byte("Available 132000000000 132500000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err := F04(dir); err != nil || len(obs) != 1 || obs[0].Result != "fail" || !strings.Contains(fmt.Sprint(obs[0].Reasons), "the counter of b1 went from 3 to 3") {
		t.Errorf("F04() of a quarantined block that the slice shows Available, not counted = %+v, %v; want fail, also naming the counter", obs, err)
	}
	dir = writeF04(t, "103", moved(131, "Cooling", "Quarantined"))
	if err := os.WriteFile(filepath.Join(dir, "blockquarantines.json"), []byte(`{"kind":"List","items":[{"spec":{"node":"w2","block":"b1","reason":"CoolingInbound"}}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err := F04(dir); err != nil || len(obs) != 1 || obs[0].Result != "fail" {
		t.Errorf("F04() with another node's BlockQuarantine = %+v, %v; want fail", obs, err)
	}
	for _, log := range []string{"", moved(131, "Cooling", "Quarantined")} {
		dir := writeF04(t, "103", log)
		for _, f := range []string{"last-state.txt", "record-read.txt"} {
			if err := os.Remove(filepath.Join(dir, f)); err != nil {
				t.Fatal(err)
			}
		}
		if obs, err := F04(dir); err != nil || len(obs) != 1 || obs[0].Result != "void" {
			t.Errorf("F04() with later events %q and without the files = %+v, %v; want void", log, obs, err)
		}
	}
}

// Packets that the node saw fail the run when the block's counter did not
// move, wherever the block went, unless it was not Cooling when they were
// sent.
func TestF04NotCounted(t *testing.T) {
	for _, tt := range []struct {
		name, after, seen, log string
		want                   runjson.JudgmentResult
	}{
		{"seen, then Available", "3", "100", moved(131, "Cooling", "Available"), "fail"},
		{"seen, still Cooling", "3", "100", "", "fail"},
		{"seen, not Cooling", "3", "100", moved(104, "Cooling", "Quarantined"), "void"},
		{"seen, the counter smaller", "0", "100", moved(131, "Cooling", "Available"), "void"},
		{"seen and counted", "103", "100", moved(131, "Cooling", "Quarantined"), "holds"},
		{"not seen", "3", "0", moved(131, "Cooling", "Available"), "void"},
	} {
		dir := writeF04(t, tt.after, tt.log)
		if err := os.WriteFile(filepath.Join(dir, "node-seen.txt"), []byte(tt.seen), 0o644); err != nil {
			t.Fatal(err)
		}
		if obs, err := F04(dir); err != nil || len(obs) != 1 || obs[0].Result != tt.want {
			t.Errorf("%s: F04() = %+v, %v; want %s", tt.name, obs, err, tt.want)
		}
	}
}

// A log that kubelet did not read to its end voids the run, unless what it
// has or the slice shows a failure after an injection made in Cooling.
func TestF04CutLog(t *testing.T) {
	quarantined := moved(131, "Cooling", "Quarantined")
	for _, tt := range []struct {
		name, after, state, log string
		want                    runjson.JudgmentResult
	}{
		{"quarantined", "103", "Quarantined 132000000000 132500000000", quarantined, "void"},
		{"offered again", "103", "Quarantined 132000000000 132500000000", moved(131, "Cooling", "Available"), "fail"},
		{"offered again after Quarantined", "103", "Quarantined 132000000000 132500000000", quarantined + moved(140, "Quarantined", "Available"), "fail"},
		{"quarantined, the slice Available", "103", "Available 132000000000 132500000000", quarantined, "fail"},
		{"still Cooling", "103", "Quarantined 132000000000 132500000000", "", "void"},
		{"still Cooling, the slice Available", "103", "Available 132000000000 132500000000", "", "fail"},
		{"still Cooling, the slice Available, a late injection", "103", "Available 132000000000 132500000000", "", "void"},
		{"still Cooling, the slice too for a minute", "103", "Cooling 160000000000 160000000001", "", "fail"},
		{"seen, not counted, the slice Cooling later", "3", "Cooling 110000000000 110500000000", "", "fail"},
		{"seen, not counted, the slice Cooling before", "3", "Cooling 104000000000 104500000000", "", "void"},
		{"seen, not counted, then Available", "3", "Available 132000000000 132500000000", moved(131, "Cooling", "Available"), "fail"},
	} {
		dir := writeF04(t, tt.after, tt.log+`failed to open log file "0.log"`)
		files := map[string]string{"last-state.txt": tt.state, "node-seen.txt": "100"}
		if strings.Contains(tt.name, "late injection") {
			files["injector.txt"] = "sent 1 160 131000000000\n"
		}
		for f, s := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if obs, err := F04(dir); err != nil || len(obs) != 1 || obs[0].Result != tt.want {
			t.Errorf("%s: F04() = %+v, %v; want %s", tt.name, obs, err, tt.want)
		} else if !slices.ContainsFunc(obs[0].Reasons, func(r runjson.Reason) bool { return strings.Contains(string(r), "log was not read whole") }) {
			t.Errorf("%s: F04() = %+v, want a reason for the cut log", tt.name, obs)
		}
	}
}

// Without a whole list of the BlockQuarantines a block that went to
// Quarantined voids the run, and what the record and the slice show wrong
// still fails it.
func TestF04NoList(t *testing.T) {
	quarantined := moved(131, "Cooling", "Quarantined")
	for _, list := range []string{"{}", `{"kind":"List","items":null}`, `{"kind":"List","items":[`, ""} {
		for _, tt := range []struct {
			name, state, log string
			want             runjson.JudgmentResult
		}{
			{"quarantined", "Quarantined", quarantined, "void"},
			{"offered again", "Quarantined", moved(131, "Cooling", "Available"), "fail"},
			{"offered again after Quarantined", "Quarantined", quarantined + moved(140, "Quarantined", "Available"), "fail"},
			{"quarantined, the slice Available", "Available", quarantined, "fail"},
		} {
			dir := writeF04(t, "103", tt.log)
			edit(t, dir, "blockquarantines.json", list)
			edit(t, dir, "last-state.txt", tt.state+" 132000000000 132500000000\n")
			obs, err := F04(dir)
			if err != nil || len(obs) != 1 || obs[0].Result != tt.want || !strings.Contains(fmt.Sprint(obs[0].Reasons), "blockquarantines.json") {
				t.Errorf("%s, list %q: F04() = %+v, %v; want %s, naming the list", tt.name, list, obs, err, tt.want)
			}
		}
	}
}

func TestF04Files(t *testing.T) {
	tests := []struct {
		name, file, content string
		remove              bool
		want                string
	}{
		{name: "no counter after", file: "counter-after.txt", remove: true, want: "no such file or directory"},
		{name: "no count of the node", file: "node-seen.txt", remove: true, want: "node-seen.txt"},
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
