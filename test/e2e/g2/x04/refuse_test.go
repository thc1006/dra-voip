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

package x04

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// claimEvent is a watch event of claim uid, with block unless it is "".
func claimEvent(uid, block string) string {
	status := "{}"
	if block != "" {
		status = fmt.Sprintf(`{"allocation": {"devices": {"results": [{"request": "endpoint", "driver": "dra.voip", "pool": "worker-a", "device": %q}]}}}`, block)
	}
	return fmt.Sprintf(`{"type": "MODIFIED", "object": {"metadata": {"name": "claim", "uid": %q}, "status": %s}}`+"\n", uid, status)
}

// writeWatch writes the claims' watch into dir, whole or cut short.
func writeWatch(t *testing.T, dir, watch string, whole bool) {
	t.Helper()
	files := map[string]string{"watch-resourceclaims.json": watch}
	if whole {
		files["watch-resourceclaims.whole"] = ""
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefuseLayers(t *testing.T) {
	handed := strings.Join([]string{claimEvent(claimA, ""), claimEvent(claimA, "b-1"), claimEvent("b", "b-2"), claimEvent("c", ""), claimEvent(claimA, ""), claimEvent("c", "b-1")}, "")
	shared := strings.Join([]string{claimEvent(claimA, "b-1"), claimEvent("c", "b-1"), claimEvent(claimA, "")}, "")
	state := func(at int64, to string) ev {
		return ev{"p1", at, "block-state", map[string]string{"block": "b-1", "to": to}}
	}
	authorize := func(at int64, claim, result string) ev {
		return ev{"p1", at, "authorize-result", map[string]string{"claim": claim, "result": result}}
	}
	turn := record(state(5, "Available"), authorize(8, claimA, "OK"), state(10, "Cleaning"), authorize(40, "c", "Unavailable"), state(50, "Available"), authorize(70, "c", "OK"))
	early := record(state(10, "Cleaning"), authorize(40, "c", "OK"), state(50, "Available"))
	earlier := []ev{state(1, "Cleaning"), state(2, "Cooling"), state(3, "Available")}
	ours := []ev{{"p1", 8, "prepare-result", map[string]string{"claim": claimA, "cdiID": "dra.voip/endpoint=a"}}, state(10, "Cleaning"), state(50, "Available"), authorize(70, "c", "OK")}
	lost := slices.Delete(slices.Clone(turn), 3, 4)
	noAvailable := slices.Delete(slices.Clone(turn), 4, 5)
	// The wait of relay-c's claim c ends at 30 in stale-sender.
	ofC := handed + `{"type": "MODIFIED", "object": {"metadata": {"namespace": "voip-ns2", "uid": "c", "ownerReferences": [{"kind": "Pod", "name": "relay-c"}]}}}` + "\n"
	lateLoss := record(state(10, "Cleaning"), authorize(40, "c", "OK"), state(50, "Available"), state(60, "Cleaning"))
	for _, tc := range []struct {
		name, variant, watch string
		whole                bool
		record               []events.Event
		want                 string
	}{
		{"handed over", "main", handed, true, turn, "holds"},
		{"A's claim deleted with its allocation", "main", claimEvent(claimA, "b-1") + strings.Replace(claimEvent(claimA, "b-1"), "MODIFIED", "DELETED", 1) + claimEvent("c", "b-1"), true, turn, "holds"},
		{"an earlier turn", "main", handed, true, record(append(slices.Clone(earlier), ours...)...), "holds"},
		{"an earlier turn, authorized early", "main", handed, true, record(append(slices.Clone(earlier), append(ours[:2:2], authorize(40, "c", "OK"), state(50, "Available"))...)...), "fail claim c was authorized in event 6"},
		{"an earlier turn, no Prepare of A", "main", handed, true, record(append(slices.Clone(earlier), ours[1:]...)...), "void b-1 went to Cleaning 2 times"},
		{"two claims on the block", "main", shared, true, turn, "fail claim c was allocated b-1 while A's claim held it"},
		{"two claims, the watch cut short", "main", shared, false, turn, "fail claim c was allocated b-1"},
		{"the watch cut short", "main", handed, false, turn, "void the watch of the claims is not whole"},
		{"a torn watch", "main", handed + "{", true, turn, "void the watch of the claims is not whole"},
		{"A's claim not in the watch", "main", claimEvent("c", "b-1"), true, turn, "void the watch never showed A's claim with b-1"},
		{"authorized before Available", "main", handed, true, early, "fail claim c was authorized in event 2 of process p1"},
		{"authorized, never Available again", "stale-sender", handed, true, early[:2], "fail claim c was authorized in event 2"},
		{"the log of the process that ended the Cleaning missing", "main", handed, true, record(state(5, "Available"), authorize(8, claimA, "OK"), state(10, "Cleaning"), ev{"p1", 12, "stop", nil},
			ev{"p3", 50, "block-state", map[string]string{"block": "b-1", "from": "Cooling", "to": "Available"}}, ev{"p3", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}}),
			"void the record may lack a state of b-1 before event 1 of process p3"},
		{"in use again after its Cleaning", "stale-sender", ofC, true, record(state(10, "Cleaning"), ev{"p1", 12, "block-state", map[string]string{"block": "b-1", "from": "Cleaning", "to": "Serving"}},
			state(14, "Draining"), state(16, "Cleaning"), authorize(40, "c", "Unavailable")), "fail b-1 went from Cleaning to Serving in event 2"},
		{"another block that C got granted while Cooling", "main", handed + claimEvent("c", "b-2"), true, append(slices.Clone(turn), event(7, 80, "block-state", `{"block": "b-2", "from": "Cooling", "to": "Prepared"}`)),
			"fail b-2 went from Cooling to Prepared in event 7"},
		{"a block that C never had granted while Cooling", "main", handed, true, append(slices.Clone(turn), event(7, 80, "block-state", `{"block": "b-2", "from": "Cooling", "to": "Prepared"}`)), "holds"},
		{"never authorized, never Available again", "stale-sender", ofC, true, turn[:4], "holds"},
		{"a record that ended before the wait", "stale-sender", ofC, true, turn[:3], "void the process that logged Cleaning has no event later than"},
		{"Available again, in stale-sender", "stale-sender", handed, true, turn[:5], "holds"},
		{"a process missing in the wait", "stale-sender", ofC, true, record(state(10, "Cleaning"), state(15, "Quarantined"), ev{"p1", 20, "stop", nil}, ev{"p3", 60, "start", nil}), "void the process that logged Cleaning has no event later than"},
		{"a wait of another claim", "stale-sender", handed, true, turn[:4], "void the watch of the claims does not show c as relay-c's"},
		{"never Available again", "main", handed, true, turn[:4], "void the record never showed b-1 Available again"},
		{"no event, in stale-sender", "stale-sender", handed, true, nil, "void an AuthorizeStart of claim c may be missing: the record has no events"},
		{"the Available lost", "main", handed, true, noAvailable, "void an AuthorizeStart of claim c may be missing"},
		{"authorized, then an event lost", "main", handed, true, slices.Delete(slices.Clone(lateLoss), 2, 3), "fail claim c was authorized in event 2"},
		{"an event lost before Available", "main", handed, true, lost, "void an AuthorizeStart of claim c may be missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, tc.record, nil)
			writeWatch(t, dir, tc.watch, tc.whole)
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): time.Unix(0, 30).UTC().Format(time.RFC3339Nano) + " row 20\n"})
			if o, err := RefuseLayers(dir, tc.variant); err != nil || !first(o, "x04-refuse-layers", tc.want) {
				t.Errorf("RefuseLayers() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	stillFails(t, func() string {
		dir := writeRun(t, turn, nil)
		writeWatch(t, dir, shared, true)
		return dir
	}, func(dir string) (g1.Observation, error) { return RefuseLayers(dir, "main") }, "node-worker-a-node-1.log")
	// The driver ends in order when relay B takes A's block.
	dir := writeRun(t, nil, nil)
	writeWatch(t, dir, claimEvent(claimA, "b-1")+claimEvent("b", "b-1"), true)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "handover.json"): fmt.Sprintf(`{"block": "b-1", "old": %q}`, claimA)})
	if o, err := RefuseLayers(dir, "main"); err != nil || !first(o, "x04-refuse-layers", "fail claim b was allocated b-1 while A's claim held it") {
		t.Errorf("RefuseLayers() of a run whose B took A's block = %+v, %v; want it to fail", o, err)
	}
	lackingFiles(t, func() string {
		dir := writeRun(t, turn, nil)
		writeWatch(t, dir, handed, true)
		return dir
	}, func(dir string) (g1.Observation, error) { return RefuseLayers(dir, "main") }, "watch-resourceclaims.json", "handover.json", "node-worker-a-node-1.log")
}

// TestRefuseLayersGrant has a node that restarts while it cleans A's block
// and then grants the block to C. Only a grant from Available means that
// the log of a process in between is missing.
func TestRefuseLayersGrant(t *testing.T) {
	const claimC = "22222222-3333-4444-5555-666666666666"
	move := func(p string, at int64, from, to string) ev {
		return ev{p, at, "block-state", map[string]string{"block": refusedBlock, "from": from, "to": to}}
	}
	for from, want := range map[string]string{"Serving": "fail", "Cleaning": "fail", "Cooling": "fail", "Quarantined": "fail", "Available": "void"} {
		for variant, newClaim := range map[string]string{"main": claimC, "stale-sender": claimC, "refuse": ""} {
			dir := writeRun(t, record(move("p1", 8, "Serving", "Draining"), move("p1", 10, "Draining", "Cleaning"), ev{"p1", 15, "stop", nil},
				move("p2", 59, from, "Prepared"), ev{"p2", 60, "prepare-result", map[string]string{"claim": claimC, "cdiID": "x"}},
				ev{"p2", 61, "authorize-result", map[string]string{"claim": claimC, "result": "OK"}}, ev{"p2", 200, "external-lock", nil}), nil)
			writeWatch(t, dir, claimEvent(claimA, refusedBlock)+claimEvent(claimA, "")+claimEvent(claimC, refusedBlock), true)
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "handover.json"): fmt.Sprintf(`{"block": %q, "new": %q, "old": %q}`, refusedBlock, newClaim, claimA)})
			o, err := RefuseLayers(dir, variant)
			named := strings.Contains(fmt.Sprint(o.Reasons), fmt.Sprintf("%s went from %s to Prepared in event 1 of process p2", refusedBlock, from))
			if err != nil || string(o.Result) != want || named != (want == "fail") {
				t.Errorf("RefuseLayers(%s) of a grant from %s = %+v, %v; want %s", variant, from, o, err, want)
			}
		}
	}
}

// TestRefuseLayersMissingLog has the log of a second process empty, with
// only a broken line, or not there. That process may have made the block
// Available.
func TestRefuseLayersMissingLog(t *testing.T) {
	const claimC = "22222222-3333-4444-5555-666666666666"
	cleaning := func(block string) ev {
		return ev{"p1", 10, "block-state", map[string]string{"block": block, "to": "Cleaning"}}
	}
	prepared := func(p string, at int64, claim string) ev {
		return ev{p, at, "prepare-result", map[string]string{"claim": claim, "cdiID": "x"}}
	}
	taken := func(p string, at int64) []ev {
		return []ev{prepared(p, at, claimC), {p, at + 1, "authorize-result", map[string]string{"claim": claimC, "result": "OK"}}, {p, at + 2, "external-lock", nil}}
	}
	for _, tc := range []struct {
		name   string
		record []ev
		want   string
	}{
		{"by the first process shown", taken("p3", 60), "void"},
		{"by the next process after a Cleaning", append([]ev{cleaning(refusedBlock), {"p1", 12, "stop", nil}}, taken("p3", 60)...), "void"},
		{"before a Cleaning", append(taken("p1", 5), cleaning(refusedBlock)), "void"},
		{"in another block's Cleaning", append([]ev{cleaning("b-2")}, taken("p1", 60)...), "void"},
		{"after a refusal of A", append([]ev{{"p1", 3, "prepare-result", map[string]string{"claim": claimA, "error": "x"}}}, taken("p1", 60)...), "void"},
		{"in Cleaning", append([]ev{cleaning(refusedBlock)}, taken("p1", 60)...), "fail"},
		{"while A had it", append([]ev{prepared("p1", 3, claimA)}, taken("p1", 60)...), "fail"},
		{"in Cleaning after a restart", append([]ev{prepared("p0", 3, claimA), {"p0", 4, "stop", nil}, cleaning(refusedBlock)}, taken("p1", 60)...), "fail"},
	} {
		for log, second := range map[string]string{"empty": "", "broken": events.Prefix + "{\n", "missing": "-"} {
			for _, variant := range []string{"main", "refuse"} {
				dir := writeRun(t, record(tc.record...), nil)
				watch := claimEvent(claimA, refusedBlock) + claimEvent(claimA, "") + claimEvent(claimC, refusedBlock)
				if variant == "refuse" {
					watch = claimEvent(claimA, refusedBlock) + claimEvent(claimC, refusedBlock)
				}
				writeWatch(t, dir, watch, true)
				files := map[string]string{filepath.Join(dir, "handover.json"): fmt.Sprintf(`{"block": %q, "new": %q, "old": %q}`, refusedBlock, claimC, claimA)}
				if second != "-" {
					files[filepath.Join(dir, "node-worker-a-node-2.log")] = second
				}
				labfake.WriteFiles(t, files)
				// One sample is from C's Prepare, one from after the record.
				writeSample(t, dir, "0", `{"from": 60, "boottime": 61}`, claimC, "")
				writeSample(t, dir, "1", `{"from": 90, "boottime": 91}`, claimC, "")
				o, err := RefuseLayers(dir, variant)
				reasons := fmt.Sprint(o.Reasons)
				if err != nil || string(o.Result) != tc.want || (second != "-") != strings.Contains(reasons, "node-worker-a-node-2.log has no event") {
					t.Errorf("RefuseLayers(%s) with C taken %s and a log %s = %+v, %v; want %s", variant, tc.name, log, o, err, tc.want)
				}
				early := []string{"was authorized in event"}
				if variant == "refuse" {
					early = append(early, "was prepared in event", "sample 0 shows")
				}
				for _, r := range early {
					n := 0
					for _, reason := range o.Reasons {
						if strings.Contains(string(reason), r) && strings.HasSuffix(string(reason), "may be missing") == (tc.want == "void") {
							n++
						}
					}
					if n != 1 {
						t.Errorf("RefuseLayers(%s) with C taken %s and a log %s = %+v; want %q as a %s", variant, tc.name, log, o, r, tc.want)
					}
				}
				if variant == "refuse" && !strings.Contains(reasons, "sample 1 shows") {
					t.Errorf("RefuseLayers(refuse) with a log %s = %+v; want sample 1 named", log, o)
				}
			}
		}
	}
}

// refusedDef is the def of the block that the samples hold.
var refusedDef = []string{endpoint.SchemaLine, "realm=lab", "localIP=10.77.0.11", "advertisedIP=10.77.0.11", "media=udp:20000-20003",
	"gateIngress=udp:10.77.0.11:16400", "relayBackend=tcp:127.0.0.1:26400", "kamailioSetID=1", "authority=dra"}

// writeSample writes sample name into dir as the driver does: files, and
// a state.db in which holder has the block of refusedDef and grantee a
// grant intent for it, or for block B with "UID on B". With "" there is no
// block, or no intent.
func writeSample(t *testing.T, dir, name, files, holder, grantee string) {
	t.Helper()
	tmp := t.TempDir()
	if err := state.CreateDB(tmp, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(tmp, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		const r = "lab.10.77.0.11"
		err := tx.CreateRecord(r, state.Gen{Incarnation: 1})
		if holder != "" {
			err = errors.Join(err, tx.AddBlock(r, state.BlockRecord{Def: refusedDef, State: "Prepared", ClaimUID: holder,
				StateBootID: "3f1d2c4b-5a69-4e7f-8a9b-0c1d2e3f4a5b"}))
		}
		if err != nil || grantee == "" {
			return err
		}
		uid, block, _ := strings.Cut(grantee, " on ")
		return tx.WriteGrantIntent(r, ids.TxnID{1}, state.Intent{Kind: state.IntentGrant, State: state.IntentWritten,
			Body: state.IntentBody{Block: cmp.Or(block, refusedBlock), ToState: "Prepared", ClaimUID: uid}}, state.GrantFiles{Endpoint: []byte("e"), CDI: []byte("c")})
	})
	to := filepath.Join(dir, "refused", name)
	if err := errors.Join(err, db.Close(), os.MkdirAll(filepath.Dir(to), 0o755), os.Rename(filepath.Join(tmp, state.DBName), to+".db"),
		os.WriteFile(to+".json", []byte(files), 0o644)); err != nil {
		t.Fatal(err)
	}
}

var refusedBlock = endpoint.NameOf([]byte(strings.Join(refusedDef, "\n") + "\n"))

func TestRefuseLayersRefused(t *testing.T) {
	const claimC = "22222222-3333-4444-5555-666666666666"
	state := func(at int64, to string) ev {
		return ev{"p1", at, "block-state", map[string]string{"block": refusedBlock, "to": to}}
	}
	prepare := func(at int64, key, value string) ev {
		return ev{"p1", at, "prepare-result", map[string]string{"claim": claimC, key: value}}
	}
	held := prepare(5, "error", "try again later: BlockHeld: block "+refusedBlock+" is held by claim "+claimA)
	cooling := prepare(40, "error", "BlockNotAvailable: block "+refusedBlock+" is Cooling")
	again := []ev{state(50, "Available"), prepare(60, "cdiID", "dra.voip/endpoint="+claimC)}
	refused := append([]ev{held, state(10, "Cleaning"), cooling}, again...)
	written := claimEvent(claimA, refusedBlock) + claimEvent(claimC, refusedBlock) + claimEvent(claimA, "")
	const clean = `{"from": 44, "boottime": 45, "spec": false, "config": false}`
	driverSamples := []string{"held", "cleaning"}
	type sample struct{ files, holder, grantee string }
	before := sample{clean, claimA, ""}
	after := sample{`{"from": 51, "boottime": 52}`, claimA, ""} // in place of one that a row lacks
	for _, tc := range []struct {
		name, watch string
		record      []ev
		samples     []sample
		want        string
	}{
		{"refused twice", written, refused, []sample{before}, "holds"},
		{"its files and hold after Available", written, refused, []sample{before, {`{"boottime": 55, "spec": true, "config": true}`, claimC, claimC}}, "holds"},
		{"prepared early", written, append([]ev{held, state(10, "Cleaning"), prepare(40, "cdiID", "dra.voip/endpoint="+claimC)}, again...), []sample{before},
			"fail claim " + claimC + " was prepared in event 3"},
		{"a third claim on the block", claimEvent(claimA, refusedBlock) + claimEvent(claimC, refusedBlock) + claimEvent("d", refusedBlock), refused, []sample{before},
			"fail claim d was allocated"},
		{"the allocation not written", claimEvent(claimA, refusedBlock) + claimEvent(claimA, "") + claimEvent(claimC, refusedBlock), refused, []sample{before},
			"void the allocation of " + refusedBlock + " to claim " + claimC + " was not written"},
		{"another refusal", written, append([]ev{held, state(10, "Cleaning"), prepare(40, "error", "no localIP")}, again...), []sample{before},
			"void claim " + claimC + `, with the allocation {"devices":{"results":[{"request":"endpoint","driver":"dra.voip","pool":"worker-a","device":"` + refusedBlock + `"`},
		{"no Prepare before Available", written, append([]ev{state(10, "Cleaning")}, again...), []sample{before}, "void no Prepare of claim " + claimC},
		{"the Available lost", written, refused, []sample{before}, "void an AuthorizeStart of claim " + claimC + " may be missing"},
		{"a CDI spec", written, refused, []sample{{`{"boottime": 45, "spec": true}`, claimA, ""}}, "fail sample held shows"},
		{"a config directory", written, refused, []sample{{`{"boottime": 45, "config": true}`, claimA, ""}}, "fail sample held shows"},
		{"a hold", written, refused, []sample{{clean, claimC, ""}}, "fail sample held shows"},
		{"a grant intent", written, refused, []sample{before, {clean, claimA, claimC}}, "fail sample cleaning shows"},
		{"a grant intent for another block", written, refused, []sample{before, {clean, claimA, claimC + " on ep-0123456789abcdef01234567"}}, "fail sample cleaning shows"},
		{"A's own grant intent", written, refused, []sample{{clean, claimA, claimA}}, "holds"},
		{"no block in state.db", written, refused, []sample{before, {clean, "", ""}}, "void sample cleaning is not whole: no block"},
		{"a sample begun before the first refusal", written, refused, []sample{{`{"from": 4, "boottime": 45}`, claimA, ""}}, "void no whole sample of worker-a"},
		{"a sample between the refusals only", written, refused, []sample{{`{"from": 20, "boottime": 30}`, claimA, ""}}, "holds"},
		{"a hold before the first refusal", written, append([]ev{{"p1", 1, "prepare-result", map[string]string{"claim": claimA, "cdiID": "x"}}}, refused...),
			[]sample{{`{"boottime": 4}`, claimC, ""}, before}, "fail sample held shows"},
		{"a sample without its times", written, refused, []sample{before, {`{}`, claimA, ""}}, "void sample cleaning is not whole: it has no boottime"},
		{"no sample", written, refused, nil, "void no whole sample of worker-a"},
		{"a sample after Available only", written, refused, []sample{{`{"from": 44, "boottime": 50}`, claimA, ""}}, "void no whole sample of worker-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evs := record(tc.record...)
			if tc.name == "the Available lost" {
				evs = slices.Delete(evs, 3, 4)
			}
			dir := writeRun(t, evs, nil)
			writeWatch(t, dir, tc.watch, true)
			handover := fmt.Sprintf(`{"block": %q, "new": %q, "old": %q}`, refusedBlock, claimC, claimA)
			if err := os.WriteFile(filepath.Join(dir, "handover.json"), []byte(handover), 0o644); err != nil {
				t.Fatal(err)
			}
			for i, name := range driverSamples {
				s := after
				if i < len(tc.samples) {
					s = tc.samples[i]
				}
				writeSample(t, dir, name, s.files, s.holder, s.grantee)
			}
			if o, err := RefuseLayers(dir, "refuse"); err != nil || !first(o, "x04-refuse-layers", tc.want) {
				t.Errorf("RefuseLayers() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	// Each sample of the driver must be there, even beside a whole one.
	for _, name := range driverSamples {
		dir := writeRun(t, record(refused...), nil)
		writeWatch(t, dir, written, true)
		for _, n := range driverSamples {
			writeSample(t, dir, n, clean, claimA, "")
		}
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "handover.json"): fmt.Sprintf(`{"block": %q, "new": %q, "old": %q}`, refusedBlock, claimC, claimA)})
		if err := os.Remove(filepath.Join(dir, "refused", name+".json")); err != nil {
			t.Fatal(err)
		}
		if o, err := RefuseLayers(dir, "refuse"); err != nil || !first(o, "x04-refuse-layers", "void sample "+name+" was not kept") {
			t.Errorf("RefuseLayers() without refused/%s.json = %+v, %v; want void", name, o, err)
		}
	}
	// Without its state.db a sample is not whole, but its files still count.
	for files, want := range map[string]string{clean: "void sample held is not whole", `{"boottime": 45, "spec": true}`: "fail sample held shows"} {
		dir := writeRun(t, record(refused...), nil)
		writeWatch(t, dir, written, true)
		writeSample(t, dir, "held", files, claimA, "")
		if err := errors.Join(os.Remove(filepath.Join(dir, "refused", "held.db")),
			os.WriteFile(filepath.Join(dir, "handover.json"), fmt.Appendf(nil, `{"block": %q, "new": %q, "old": %q}`, refusedBlock, claimC, claimA), 0o644)); err != nil {
			t.Fatal(err)
		}
		if o, err := RefuseLayers(dir, "refuse"); err != nil || !first(o, "x04-refuse-layers", want) {
			t.Errorf("RefuseLayers() without state.db, files %s = %+v, %v; want %q", files, o, err, want)
		}
	}
}
