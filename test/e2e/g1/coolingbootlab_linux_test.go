//go:build e2e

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

package g1

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// coolingBootVariants are COOLING's variants on the lab, where worker-a
// reboots while a block cools.
var coolingBootVariants = []string{"boot-quiet", "boot-inbound", "boot-table-late"}

// TestCoolingBootLab runs COOLING's boot variants on the lab, as TestD11
// runs D11-G1's.
//
//	LAB_HOST=host go test ./test/e2e/g1 -tags e2e -count=1 -timeout 120m -run TestCoolingBootLab -args -env=lab -evidence=DIR -stage=STAGE -purpose=check
func TestCoolingBootLab(t *testing.T) {
	labCase(t, labSpec{caseID: "COOLING", variants: coolingBootVariants, images: StageImages, judge: judgeCoolingBoot})
}

// judgeCoolingBoot reads what d11.sh collected in dir/raw for a boot
// variant, lists it in r's files, judges it and sets r's verdict.
func judgeCoolingBoot(t *testing.T, r *VariantRun, dir string) []Observation {
	raw := labRaw{t, r, dir, map[string]string{}}
	logs := []string{"cooling/dra-voip-node.log", "after/dra-voip-node-previous.log", "after/dra-voip-node.log"}
	block := raw.field("harness-log", "cooling.txt", 0)
	c := Rebooted{Block: block,
		Boots: [2]string{raw.field("kernel-state", "before/boot-id.txt", 0), raw.field("kernel-state", "after/boot-id.txt", 0)},
		Record: joined(raw.record("dra-voip-node-cooling", "component-log", logs[0]),
			raw.record("dra-voip-node-previous", "component-log", logs[1]),
			raw.record("dra-voip-node-after", "component-log", logs[2]))}
	c.Before, _ = storedBlock(t, raw.stateDB("cooling/state"), block)
	c.After, _ = storedBlock(t, raw.stateDB("after/state-boot"), block)
	// The first line of table.txt is /proc/uptime's CLOCK_BOOTTIME.
	if s, err := strconv.ParseFloat(raw.field("harness-log", "after/table.txt", 0), 64); err == nil {
		c.Table = int64(s * float64(time.Second))
	}
	var bqs v1alpha1.BlockQuarantineList
	bqErr := json.Unmarshal(raw.read("quarantines-after", "api-snapshot", "after/quarantines.json"), &bqs)
	if bqErr == nil && bqs.Items == nil {
		bqErr = errors.New("no items")
	}
	if bqErr != nil {
		t.Logf("quarantines.json: %v", bqErr)
	}
	cooled := Cooled{Block: block, Record: c.Record, Quarantines: bqs.Items}
	const packetsBefore = "after/packets-before.txt"
	if r.Variant == "boot-inbound" {
		// packets prints the count, then the time on worker-a it was read.
		// cooled.Before stays 0, the block's base in a new boot.
		cooled.Reason = "CoolingInbound"
		cooled.After, _ = strconv.ParseUint(raw.field("harness-log", "after/packets-after.txt", 0), 10, 64)
		if ns, err := strconv.ParseInt(raw.field("harness-log", "after/packets-after.txt", 1), 10, 64); err == nil {
			cooled.Sent = time.Unix(0, ns)
		}
		n, err := strconv.ParseUint(raw.field("harness-log", packetsBefore, 0), 10, 64)
		ns, nsErr := strconv.ParseInt(raw.field("harness-log", packetsBefore, 1), 10, 64)
		switch err := errors.Join(err, nsErr); {
		case err != nil:
			raw.broken[packetsBefore] = fmt.Sprintf("%s has no count and time: %v", packetsBefore, err)
		case cooled.Sent.IsZero(): // no second count to compare with
		case time.Unix(0, ns).After(cooled.Sent):
			raw.broken[packetsBefore] = packetsBefore + " was read after the count that follows the packet"
		case n >= cooled.After:
			raw.broken[packetsBefore] = fmt.Sprintf("%s has %d already, and the count after the packet is %d", packetsBefore, n, cooled.After)
		}
	}
	r.Injections = append(r.Injections, runjson.Injection{ID: "vm-reset", Kind: "vm-reset", Observer: "lab-host", Host: "worker-a",
		Clock: "CLOCK_REALTIME", Observed: c.Boots[1] != "" && c.Boots[0] != c.Boots[1]})
	obs := []Observation{CoolingBootPrecondition(c), CoolingBootBase(c), CoolingBootTimer(c)}
	if r.Variant == "boot-table-late" {
		obs = append(obs, CoolingBootNoTable(c))
	}
	in := CoolingInbound(cooled)
	_, to, left := leftCooling(c.Record, block)
	inbound := r.Variant == "boot-inbound"
	quarantined := slices.ContainsFunc(bqs.Items, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block })
	broken := slices.ContainsFunc(logs, func(name string) bool { return raw.broken[name] != "" })
	switch {
	case !inbound && quarantined:
		// No packet was sent: a fail whatever the record shows.
		if in.Result != "fail" {
			in = NewObservation(in.Kind, []string{block + " has a BlockQuarantine, and no packet was sent"}, nil)
		}
	case in.Result == "void":
	// The block may have left Cooling where the record does not show it, or
	// a file is missing.
	case !left && (broken || !wentOn(c.Record, c.Boots[1], c.Table, cooled.Sent)),
		inbound && cooled.Sent.IsZero(),
		left && bqErr != nil && inbound == (to == "Quarantined"):
		in = NewObservation(in.Kind, nil, []string{"the files that could be read do not show what became of " + block})
	}
	raw.void(&in, packetsBefore)
	obs = append(obs, in)
	// Not the precondition, which would hide a fail.
	for i := range obs[1:] {
		raw.void(&obs[i+1], logs...)
	}
	r.Observations = obs
	r.Judge()
	return obs
}

// joined returns the events of records in order, each once: the logs
// d11.sh takes of one process overlap.
func joined(records ...[]events.Event) []events.Event {
	var out []events.Event
	seen := map[string]bool{}
	for _, record := range records {
		for _, e := range record {
			k := fmt.Sprintf("%s %d", e.Process, e.Seq)
			if !seen[k] {
				seen[k] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// TestJudgeCoolingBootFiles reads the files of boot-inbound and
// boot-table-late as d11.sh writes them, without state.db copies.
func TestJudgeCoolingBootFiles(t *testing.T) {
	ev := func(boot string, seq, boottime, realtime int64, kind, data string) string {
		return fmt.Sprintf("dravoip-event {\"seq\":%d,\"process\":\"p-%s\",\"bootID\":%q,\"boottime\":%d,\"realtime\":%d,\"kind\":%q,\"data\":%s}\n",
			seq, boot, boot, boottime, realtime, kind, data)
	}
	s := int64(time.Second)
	// stays is a new boot, begun at 1580 s, in which the block does not leave
	// Cooling; the table is loaded at 26 s and the packet counted at 28 s.
	stays := func(first, last, end int64) map[string]string {
		return map[string]string{
			"after/dra-voip-node.log": ev("new", first, 20*s, 1600*s, "self-check", `{}`) + ev("new", last, end, 1580*s+end, "external-lock", `{}`),
			"after/table.txt":         "26.00\ntable inet dravoip { # handle 9\n}\n",
			"after/quarantines.json":  `{"items":[]}`,
			"after/packets-after.txt": "1\n1608000000000\n",
		}
	}
	// unread makes name a directory, which cannot be read.
	unread := func(raw map[string]string, name string) map[string]string {
		delete(raw, name)
		raw[name+"/x"] = ""
		return raw
	}
	// torn ends the new boot's log with a part of a line.
	torn := func(raw map[string]string) map[string]string {
		raw["after/dra-voip-node.log"] += "dravoip-event {\n"
		return raw
	}
	old := ev("old", 1, 10*s, 1000*s, "self-check", `{}`) + ev("old", 2, 500*s, 1490*s, "block-state", moveB0("Cleaning", "Cooling"))
	for _, tc := range []struct {
		variant string
		raw     map[string]string
		kind    string
		want    runjson.JudgmentResult
	}{
		{"boot-inbound", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 20*s, 1600*s, "self-check", `{}`) + ev("new", 2, 25*s, 1605*s, "register", `{}`) +
				ev("new", 3, 56*s, 1636*s, "block-state", moveB0("Cooling", "Quarantined")),
			"after/packets-before.txt": "0\n1606000000000\n",
			"after/packets-after.txt":  "1\n1610000000000\n",
			"after/quarantines.json":   `{"items":[{"spec":{"block":"b0","reason":"CoolingInbound"}}]}`,
		}, "cooling-inbound", "holds"},
		// Without the line that moves the block out of Cooling.
		{"boot-inbound", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 20*s, 1600*s, "self-check", `{}`) + ev("new", 2, 25*s, 1605*s, "register", `{}`) +
				ev("new", 3, 56*s, 1636*s, "block-state", moveB0("Cooling", "Quarantined"))[:60] + "\n",
			"after/packets-before.txt": "0\n1606000000000\n",
			"after/packets-after.txt":  "1\n1610000000000\n",
			"after/quarantines.json":   `{"items":[{"spec":{"block":"b0","reason":"CoolingInbound"}}]}`,
		}, "cooling-inbound", "void"},
		// Without quarantines.json, and with one that cannot be read whole.
		{"boot-quiet", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 56*s, 1636*s, "block-state", moveB0("Cooling", "Available")),
		}, "cooling-inbound", "void"},
		{"boot-quiet", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 56*s, 1636*s, "block-state", moveB0("Cooling", "Available")),
			"after/quarantines.json":  `{"items":[`,
		}, "cooling-inbound", "void"},
		{"boot-quiet", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 56*s, 1636*s, "block-state", moveB0("Cooling", "Available")),
			"after/quarantines.json":  `{}`,
		}, "cooling-inbound", "void"},
		{"boot-quiet", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 56*s, 1636*s, "block-state", moveB0("Cooling", "Available")),
			"after/quarantines.json":  `{"items":null}`,
		}, "cooling-inbound", "void"},
		{"boot-quiet", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 56*s, 1636*s, "block-state", moveB0("Cooling", "Quarantined")),
		}, "cooling-inbound", "fail"},
		{"boot-inbound", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 56*s, 1636*s, "block-state", moveB0("Cooling", "Quarantined")),
		}, "cooling-inbound", "void"},
		// Without the new boot's log.
		{"boot-quiet", map[string]string{"after/quarantines.json": `{"items":[]}`}, "cooling-inbound", "void"},
		{"boot-quiet", map[string]string{"after/quarantines.json": `{"items":[{"spec":{"block":"b0"}}]}`}, "cooling-inbound", "fail"},
		// The block stays in Cooling: the record goes on, ends early or has a gap.
		{"boot-quiet", stays(1, 2, 67*s), "cooling-inbound", "fail"},
		{"boot-quiet", unread(stays(1, 2, 67*s), "after/state-boot.db"), "cooling-inbound", "fail"},
		{"boot-quiet", unread(stays(1, 2, 67*s), "after/quarantines.json"), "cooling-inbound", "fail"},
		{"boot-quiet", torn(stays(1, 2, 67*s)), "cooling-inbound", "void"},
		{"boot-quiet", unread(stays(1, 2, 67*s), "after/table.txt"), "cooling-inbound", "void"},
		{"boot-quiet", stays(1, 2, 65*s), "cooling-inbound", "void"},
		{"boot-quiet", stays(1, 3, 67*s), "cooling-inbound", "void"},
		{"boot-inbound", stays(1, 2, 69*s), "cooling-inbound", "fail"},
		{"boot-inbound", stays(1, 2, 67*s), "cooling-inbound", "void"},
		{"boot-table-late", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 20*s, 1600*s, "self-check", `{}`) + ev("new", 2, 25*s, 1605*s, "register", `{}`) +
				ev("new", 3, 71*s, 1651*s, "block-state", moveB0("Cooling", "Available")),
			"after/table.txt":        "70.25\ntable inet dravoip { # handle 9\n}\n",
			"after/quarantines.json": `{"items":[]}`,
		}, "cooling-boot-no-table", "holds"},
	} {
		dir := t.TempDir()
		tc.raw["cooling.txt"] = "b0 10.78.0.11:40000\n"
		tc.raw["before/boot-id.txt"], tc.raw["after/boot-id.txt"] = "old\n", "new\n"
		tc.raw["cooling/dra-voip-node.log"], tc.raw["after/dra-voip-node-previous.log"] = old, old
		for name, data := range tc.raw {
			p := filepath.Join(dir, "raw", name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(data), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		r := VariantRun{Run: runjson.Run{Variant: runjson.Variant(tc.variant)}}
		obs := judgeCoolingBoot(t, &r, dir)
		got := map[string]string{}
		for _, o := range obs {
			got[o.Kind] = string(o.Result)
		}
		// Without state.db the precondition is void, and decides.
		if got[tc.kind] != string(tc.want) || got["cooling-boot-precondition"] != "void" || r.Verdict.Value != "INVALID" {
			t.Errorf("%s: got %v and %s, want %s %s, cooling-boot-precondition void and INVALID", tc.variant, got, r.Verdict.Value, tc.kind, tc.want)
		}
	}
}

// TestJudgeCoolingBootInbound judges boot-inbound with and without the count
// from before the packet: without it, or when it is no lower than the count
// after, a block quarantined for CoolingInbound is void.
func TestJudgeCoolingBootInbound(t *testing.T) {
	const was, is = "b9cec4c4-0000-4000-8000-00000000000a", "b9cec4c4-0000-4000-8000-00000000000b"
	s := int64(time.Second)
	before, block := blockDB(t, state.BlockRecord{State: "Cooling", StateBootID: was, StateBoottime: 500 * s, CoolingBase: 1})
	after, _ := blockDB(t, state.BlockRecord{State: "Cooling", StateBootID: is, StateBoottime: 25 * s})
	// log is a record, with the boot is begun at 1000 s.
	log := func(record ...events.Event) string {
		var out strings.Builder
		for _, e := range record {
			e.Realtime = e.Boottime
			if e.BootID == is {
				e.Realtime += 1000 * s
			}
			b, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&out, "%s%s\n", events.Prefix, b)
		}
		return strings.ReplaceAll(out.String(), `"b0"`, `"`+block+`"`)
	}
	const count, counted = "0\n1027000000000\n", "1\n1027000000000\n"
	for _, tc := range []struct {
		count, to, reason string // to "" stays in Cooling, reason "" has no BlockQuarantine
		at                int64  // of the last event, in s of the new boot
		want              string
		verdict           runjson.VerdictValue
	}{
		{count, "Quarantined", "CoolingInbound", 69, "holds", "PASS"},
		{"", "Quarantined", "CoolingInbound", 69, "void", "INVALID"},
		{"0", "Quarantined", "CoolingInbound", 69, "void", "INVALID"},
		{"0\n1029000000000\n", "Quarantined", "CoolingInbound", 69, "void", "INVALID"},
		{count, "Available", "", 69, "fail", "FAIL"},
		{"", "Available", "", 69, "fail", "FAIL"},
		{"", "Available", "", 30, "fail", "FAIL"},
		// Available before the second count, 7 s after the boot's first event.
		{count, "Available", "", 27, "void", "FAIL"},
		{"", "Available", "", 27, "void", "FAIL"},
		{"", "Available", "CounterReset", 69, "fail", "FAIL"},
		{"", "", "", 69, "fail", "FAIL"},
		{"", "Quarantined", "CounterReset", 69, "fail", "FAIL"},
		{"", "Quarantined", "", 69, "fail", "FAIL"},
		{counted, "Quarantined", "CoolingInbound", 69, "void", "INVALID"},
		{counted, "Available", "", 69, "fail", "FAIL"},
		{counted, "", "", 69, "fail", "FAIL"},
	} {
		end := booted(is, 3, tc.at, "external-lock", `{}`)
		if tc.to != "" {
			end = booted(is, 3, tc.at, "block-state", moveB0("Cooling", tc.to))
		}
		quarantines := `{"items":[]}`
		if tc.reason != "" {
			quarantines = `{"items":[{"spec":{"block":"` + block + `","reason":"` + tc.reason + `"}}]}`
		}
		old := log(booted(was, 1, 10, "self-check", `{}`), booted(was, 2, 500, "block-state", moveB0("Cleaning", "Cooling")))
		dir := t.TempDir()
		for name, data := range map[string]string{
			"cooling.txt": block + " 10.77.0.11:40000\n", "before/boot-id.txt": was + "\n", "after/boot-id.txt": is + "\n",
			"cooling/state.db": before, "cooling/state-again.db": before, "after/state-boot.db": after, "after/state-boot-again.db": after,
			"cooling/dra-voip-node.log": old, "after/dra-voip-node-previous.log": old,
			"after/dra-voip-node.log": log(booted(is, 1, 20, "self-check", `{}`), booted(is, 2, 25, "register", `{}`), end),
			"after/table.txt":         "26.00\n", "after/quarantines.json": quarantines,
			"after/packets-before.txt": tc.count, "after/packets-after.txt": "1\n1028000000000\n",
		} {
			p := filepath.Join(dir, "raw", name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(data), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		r := VariantRun{Run: runjson.Run{Variant: "boot-inbound"}}
		obs := judgeCoolingBoot(t, &r, dir)
		in := obs[len(obs)-1]
		if string(in.Result) != tc.want || r.Verdict.Value != tc.verdict {
			t.Errorf("count %q, to %q for %q at %d s: %s %q and %s, want %s and %s", tc.count, tc.to, tc.reason, tc.at, in.Result, in.Reasons, r.Verdict.Value, tc.want, tc.verdict)
		}
		if named := slices.ContainsFunc(in.Reasons, func(s runjson.Reason) bool { return strings.Contains(string(s), "packets-before.txt") }); named == (tc.count == count) {
			t.Errorf("count %q, to %q for %q at %d s: %q names packets-before.txt: %v", tc.count, tc.to, tc.reason, tc.at, in.Reasons, named)
		}
	}
}

// TestJudgeCoolingBootBroken breaks the line that moves the block out of
// Cooling, or into it in both logs that have it. What read the record is
// void, except the precondition, and a BlockQuarantine still fails the
// variant.
func TestJudgeCoolingBootBroken(t *testing.T) {
	const was, is = "b9cec4c4-0000-4000-8000-00000000000a", "b9cec4c4-0000-4000-8000-00000000000b"
	s := int64(time.Second)
	before, block := blockDB(t, state.BlockRecord{State: "Cooling", StateBootID: was, StateBoottime: 500 * s, CoolingBase: 1})
	after, _ := blockDB(t, state.BlockRecord{State: "Cooling", StateBootID: is, StateBoottime: 25 * s})
	log := func(cut bool, record ...events.Event) string {
		var out strings.Builder
		for i, e := range record {
			e.Realtime = e.Boottime
			b, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if cut && i == len(record)-1 {
				b = b[:len(b)/2]
			}
			fmt.Fprintf(&out, "%s%s\n", events.Prefix, b)
		}
		return strings.ReplaceAll(out.String(), `"b0"`, `"`+block+`"`)
	}
	quarantine := `{"items":[{"spec":{"block":"` + block + `","reason":"CoolingInbound"}}]}`
	for _, tc := range []struct {
		variant     string
		cut         string
		quarantines string
		want        string
		verdict     runjson.VerdictValue
	}{
		{"boot-quiet", "", `{"items":[]}`, "holds holds holds holds", "PASS"},
		{"boot-quiet", "out", `{"items":[]}`, "holds void void void", "INVALID"},
		{"boot-quiet", "", quarantine, "holds holds holds fail", "FAIL"},
		{"boot-quiet", "out", quarantine, "holds void void fail", "FAIL"},
		{"boot-quiet", "in", `{"items":[]}`, "holds void void void", "INVALID"},
		{"boot-quiet", "in", quarantine, "holds void void fail", "FAIL"},
		{"boot-table-late", "", `{"items":[]}`, "holds holds holds holds holds", "PASS"},
		{"boot-table-late", "out", `{"items":[]}`, "holds void void void void", "INVALID"},
		{"boot-table-late", "out", quarantine, "holds void void void fail", "FAIL"},
	} {
		old := log(tc.cut == "in", booted(was, 1, 10, "self-check", `{}`), booted(was, 2, 500, "block-state", moveB0("Cleaning", "Cooling")))
		dir := t.TempDir()
		for name, data := range map[string]string{
			"cooling.txt": block + " 10.78.0.11:40000\n", "before/boot-id.txt": was + "\n", "after/boot-id.txt": is + "\n",
			"cooling/state.db": before, "cooling/state-again.db": before, "after/state-boot.db": after, "after/state-boot-again.db": after,
			"cooling/dra-voip-node.log": old, "after/dra-voip-node-previous.log": old,
			"after/dra-voip-node.log": log(tc.cut == "out", booted(is, 1, 20, "self-check", `{}`), booted(is, 2, 25, "register", `{}`),
				booted(is, 3, 71, "block-state", moveB0("Cooling", "Available"))),
			"after/table.txt": "70.25\n", "after/quarantines.json": tc.quarantines,
		} {
			p := filepath.Join(dir, "raw", name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(data), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		r := VariantRun{Run: runjson.Run{Variant: runjson.Variant(tc.variant)}}
		var got []string
		for _, o := range judgeCoolingBoot(t, &r, dir) {
			got = append(got, string(o.Result))
		}
		if strings.Join(got, " ") != tc.want || r.Verdict.Value != tc.verdict {
			t.Errorf("%s, cut %q, %s: %s and %s %q, want %s and %s", tc.variant, tc.cut, tc.quarantines, got, r.Verdict.Value, r.Verdict.Reasons, tc.want, tc.verdict)
		}
	}
}
