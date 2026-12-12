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
	"strconv"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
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
	labCase(t, "COOLING", coolingBootVariants, judgeCoolingBoot)
}

// judgeCoolingBoot reads what d11.sh collected in dir/raw for a boot
// variant, lists it in r's files, judges it and sets r's verdict.
func judgeCoolingBoot(t *testing.T, r *VariantRun, dir string) []Observation {
	raw := labRaw{t, r, dir}
	block := raw.field("harness-log", "cooling.txt", 0)
	c := Rebooted{Block: block,
		Boots: [2]string{raw.field("kernel-state", "before/boot-id.txt", 0), raw.field("kernel-state", "after/boot-id.txt", 0)},
		Record: joined(raw.record("dra-voip-node-cooling", "component-log", "cooling/dra-voip-node.log"),
			raw.record("dra-voip-node-previous", "component-log", "after/dra-voip-node-previous.log"),
			raw.record("dra-voip-node-after", "component-log", "after/dra-voip-node.log")),
		Before: storedBlock(t, raw.stateDB("cooling/state"), block),
		After:  storedBlock(t, raw.stateDB("after/state-boot"), block)}
	// The first line of table.txt is /proc/uptime's CLOCK_BOOTTIME.
	if s, err := strconv.ParseFloat(raw.field("harness-log", "after/table.txt", 0), 64); err == nil {
		c.Table = int64(s * float64(time.Second))
	}
	var bqs v1alpha1.BlockQuarantineList
	if err := json.Unmarshal(raw.read("quarantines-after", "api-snapshot", "after/quarantines.json"), &bqs); err != nil {
		t.Logf("quarantines.json: %v", err)
	}
	cooled := Cooled{Block: block, Record: c.Record, Quarantines: bqs.Items}
	if r.Variant == "boot-inbound" {
		// packets prints the count, then the time on worker-a it was read.
		cooled.Reason = "CoolingInbound"
		cooled.Before, _ = strconv.ParseUint(raw.field("harness-log", "after/packets-before.txt", 0), 10, 64)
		cooled.After, _ = strconv.ParseUint(raw.field("harness-log", "after/packets-after.txt", 0), 10, 64)
		if ns, err := strconv.ParseInt(raw.field("harness-log", "after/packets-after.txt", 1), 10, 64); err == nil {
			cooled.Sent = time.Unix(0, ns)
		}
	}
	r.Injections = append(r.Injections, runjson.Injection{ID: "vm-reset", Kind: "vm-reset", Observer: "lab-host", Host: "worker-a",
		Clock: "CLOCK_REALTIME", Observed: c.Boots[1] != "" && c.Boots[0] != c.Boots[1]})
	obs := []Observation{CoolingBootPrecondition(c), CoolingBootBase(c)}
	if r.Variant != "boot-inbound" {
		obs = append(obs, CoolingBootTimer(c))
	}
	if r.Variant == "boot-table-late" {
		obs = append(obs, CoolingBootNoTable(c))
	}
	obs = append(obs, CoolingInbound(cooled))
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
	old := ev("old", 1, 10*s, 1000*s, "self-check", `{}`) + ev("old", 2, 500*s, 1490*s, "block-state", moveB0("Cleaning", "Cooling"))
	for _, tc := range []struct {
		variant string
		raw     map[string]string
		kind    string
	}{
		{"boot-inbound", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 20*s, 1600*s, "self-check", `{}`) + ev("new", 2, 25*s, 1605*s, "register", `{}`) +
				ev("new", 3, 56*s, 1636*s, "block-state", moveB0("Cooling", "Quarantined")),
			"after/packets-before.txt": "0\n1606000000000\n",
			"after/packets-after.txt":  "1\n1610000000000\n",
			"after/quarantines.json":   `{"items":[{"spec":{"block":"b0","reason":"CoolingInbound"}}]}`,
		}, "cooling-inbound"},
		{"boot-table-late", map[string]string{
			"after/dra-voip-node.log": ev("new", 1, 20*s, 1600*s, "self-check", `{}`) + ev("new", 2, 25*s, 1605*s, "register", `{}`) +
				ev("new", 3, 71*s, 1651*s, "block-state", moveB0("Cooling", "Available")),
			"after/table.txt":        "70.25\ntable inet dravoip { # handle 9\n}\n",
			"after/quarantines.json": `{"items":[]}`,
		}, "cooling-boot-no-table"},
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
		if got[tc.kind] != "holds" || got["cooling-boot-precondition"] != "void" || r.Verdict.Value != "INVALID" {
			t.Errorf("%s: got %v and %s, want %s holds, cooling-boot-precondition void and INVALID", tc.variant, got, r.Verdict.Value, tc.kind)
		}
	}
}
