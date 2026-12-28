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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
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
		{"two claims on the block", "main", shared, true, turn, "fail claim c was allocated b-1 while A's claim held it"},
		{"two claims, the watch cut short", "main", shared, false, turn, "fail claim c was allocated b-1"},
		{"the watch cut short", "main", handed, false, turn, "void the watch of the claims is not whole"},
		{"a torn watch", "main", handed + "{", true, turn, "void the watch of the claims is not whole"},
		{"A's claim not in the watch", "main", claimEvent("c", "b-1"), true, turn, "void the watch never showed A's claim with b-1"},
		{"authorized before Available", "main", handed, true, early, "fail claim c was authorized in event 2 of process p1"},
		{"authorized, never Available again", "stale-sender", handed, true, early[:2], "fail claim c was authorized in event 2"},
		{"never authorized, never Available again", "stale-sender", ofC, true, turn[:4], "holds"},
		{"a record that ended before the wait", "stale-sender", ofC, true, turn[:3], "void the record has no event later than"},
		{"a wait of another claim", "stale-sender", handed, true, turn[:4], "void the watch of the claims does not show c as relay-c's"},
		{"never Available again", "main", handed, true, turn[:4], "void the record never showed b-1 Available again"},
		{"no event, in stale-sender", "stale-sender", handed, true, nil, "void an AuthorizeStart of claim c may be missing: the record has no events"},
		{"the Available lost", "main", handed, true, noAvailable, "void an AuthorizeStart of claim c may be missing"},
		{"authorized, then an event lost", "main", handed, true, slices.Delete(slices.Clone(lateLoss), 2, 3), "fail claim c was authorized in event 2"},
		{"an event lost before Available", "main", handed, true, lost, "void an AuthorizeStart of claim c may be missing"},
		{"refuse", "refuse", shared, true, turn, "void the refusals of the relay"},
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
