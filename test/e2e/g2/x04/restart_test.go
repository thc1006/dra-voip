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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

func TestRestartIdentity(t *testing.T) {
	const a = "relay 10 500\nrtpengine 11 510\ngate 9001\n"
	restarted := record(ev{"p1", 10, "register", nil}, ev{"p1", 20, "stop", nil}, ev{"p2", 30, "register", nil})
	otherBoot := record(ev{"p1", 10, "register", nil}, ev{"p2", 30, "register", nil})
	otherBoot[1].BootID = "b2"
	for _, tc := range []struct {
		name   string
		record []ev
		// files has the identities that differ, and variant if not main.
		files map[string]string
		// want is each judge's result and the start of its first reason.
		wantA, wantB string
	}{
		{"kept", nil, nil, "void whether the relays connected", "void the driver does not measure"},
		{"A's RTPengine restarted", nil, map[string]string{"after-relay-a": "relay 10 500\nrtpengine 12 900\ngate 9001\n"},
			"fail relay-a was", "void the driver does not measure"},
		{"A exited", nil, map[string]string{"after-relay-a": "relay exited\n"}, "fail relay-a was", "void the driver does not measure"},
		{"B's gate changed", nil, map[string]string{"after-relay-b": "relay 10 500\nrtpengine 11 510\ngate 9002\n"},
			"void whether the relays connected", "fail relay-b was"},
		{"A drained before it should", nil, map[string]string{"variant": "restart-before-drain"}, "fail A's epoch after the restart: draining true", "void the driver does not measure"},
		{"no restart", []ev{{"p1", 10, "register", nil}}, nil, "void worker-a's record has 1 node processes", "void worker-a's record has 1"},
		{"A unread after", nil, map[string]string{"after-relay-a": ""}, "void no identity-after-relay-a.txt", "void the driver does not measure"},
		{"no RTPengine", nil, map[string]string{"before-relay-a": "relay 10 500\ngate 9001\n", "after-relay-a": "relay 10 500\ngate 9001\n"},
			"void 0 rtpengine lines", "void the driver does not measure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := restarted
			if tc.record != nil {
				rec = record(tc.record...)
			}
			dir := writeRun(t, rec, nil)
			for _, f := range []string{"before-relay-a", "after-relay-a", "before-relay-b", "after-relay-b"} {
				b, ok := tc.files[f]
				if !ok {
					b = a
				}
				if b == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, "identity-"+f+".txt"), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			db := filepath.Join(dir, "state-restarted.db")
			writeEpoch(t, db, epochA, state.Epoch{ClaimUID: claimA, Draining: state.Draining{Boottime: 5, Source: "ReportDraining"}})
			b, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "state-restarted-again.db"): string(b)})
			ra, err := RestartIdentity(dir, cmp.Or(tc.files["variant"], "main"))
			if err != nil || !first(ra, "x04-a-restart-identity", tc.wantA) {
				t.Errorf("RestartIdentity() = %+v, %v; want %q", ra, err, tc.wantA)
			}
			rb, err := BControl(dir)
			if err != nil || !first(rb, "x04-b-control", tc.wantB) {
				t.Errorf("BControl() = %+v, %v; want %q", rb, err, tc.wantB)
			}
		})
	}
	// Without the node's log, a change still fails.
	dir := writeRun(t, restarted, nil)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "identity-before-relay-a.txt"): a, filepath.Join(dir, "identity-after-relay-a.txt"): "relay exited\n"})
	if err := os.Remove(filepath.Join(dir, "node-worker-a-node-1.log")); err != nil {
		t.Fatal(err)
	}
	if o, err := RestartIdentity(dir, "main"); err != nil || !first(o, "x04-a-restart-identity", "fail relay-a was") || !strings.Contains(fmt.Sprint(o.Reasons), "observation-requirement/") {
		t.Errorf("RestartIdentity() of an A that exited, without the node's log = %+v, %v; want fail, with a void reason", o, err)
	}
	if o, err := BControl(dir); err != nil || !first(o, "x04-b-control", "void no node-worker-a-*.log") {
		t.Errorf("BControl() without the node's log = %+v, %v; want void", o, err)
	}
	dir = writeRun(t, otherBoot, nil)
	if o, err := RestartIdentity(dir, "main"); err != nil || !first(o, "x04-a-restart-identity", "void worker-a's record has boots b1 and b2") {
		t.Errorf("RestartIdentity() over two boots = %+v, %v; want void", o, err)
	}
}

func TestEpochKept(t *testing.T) {
	draining := state.Epoch{ClaimUID: claimA, Draining: state.Draining{Boottime: 5, Source: "ReportDraining"}}
	ended := draining
	ended.End = "PlannedEnd"
	for _, tc := range []struct {
		name, variant string
		ep            state.Epoch
		want          string
	}{
		{"draining", "main", draining, "holds"},
		{"serving, drained before", "main", state.Epoch{ClaimUID: claimA}, "fail A's epoch after the restart: draining false"},
		{"serving, drained after", "restart-before-drain", state.Epoch{ClaimUID: claimA}, "holds"},
		{"draining before its drain", "restart-before-drain", draining, "fail A's epoch after the restart: draining true"},
		{"ended", "main", ended, "fail A's epoch ended"},
		{"another claim's", "main", state.Epoch{ClaimUID: "99999999-2222-3333-4444-555555555555"}, "void epoch " + epochA + " is of claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, nil)
			writeEpoch(t, filepath.Join(dir, "state-restarted.db"), epochA, tc.ep)
			b, err := os.ReadFile(filepath.Join(dir, "state-restarted.db"))
			if err != nil {
				t.Fatal(err)
			}
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "state-restarted-again.db"): string(b)})
			fails, voids, err := epochKept(dir, tc.variant)
			if o := g1.NewObservation("x", fails, voids); err != nil || !first(o, "x", tc.want) {
				t.Errorf("epochKept() = %+v, %v; want %q", o, err, tc.want)
			}
			// A write during the copy, and no copy.
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "state-restarted-again.db"): string(b) + "x"})
			if _, _, err := epochKept(dir, tc.variant); err == nil || !strings.Contains(err.Error(), "changed while it was copied") {
				t.Errorf("epochKept() of two copies that differ: %v", err)
			}
			if err := os.Remove(filepath.Join(dir, "state-restarted.db")); err != nil {
				t.Fatal(err)
			}
			if _, _, err := epochKept(dir, tc.variant); err == nil {
				t.Error("epochKept() without a state.db = nil error")
			}
		})
	}
}

// first reports whether o is of kind, and its result and first reason,
// without the reason's category, start with want.
func first(o g1.Observation, kind, want string) bool {
	if o.Kind != kind || len(o.Reasons) == 0 {
		return o.Kind == kind && string(o.Result) == want
	}
	_, r, _ := strings.Cut(string(o.Reasons[0]), ": ")
	return strings.HasPrefix(string(o.Result)+" "+r, want)
}
