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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

func TestRestartIdentity(t *testing.T) {
	const a = "relay 10 500\nrtpengine 11 510\ngate 9001\n"
	restarted := record(ev{"p1", 10, "register", nil}, ev{"p1", 20, "stop", nil}, ev{"p2", 30, "register", nil}, relayBack("p2", 31, "ua", "ea"), relayBack("p2", 32, "ub", "eb"))
	otherBoot := record(ev{"p1", 10, "register", nil}, ev{"p2", 30, "register", nil})
	otherBoot[1].BootID = "b2"
	for _, tc := range []struct {
		name   string
		record []ev
		// files has the files that differ, and variant if not main.
		files map[string]string
		// want is each judge's result and the start of its first reason.
		wantA, wantB string
	}{
		{"kept", nil, nil, "holds", "void steps.txt has no row after row 6"},
		{"A's RTPengine restarted", nil, map[string]string{"after-relay-a": "relay 10 500\nrtpengine 12 900\ngate 9001\n"},
			"fail relay-a was", "void steps.txt has no row after row 6"},
		{"A exited", nil, map[string]string{"after-relay-a": "relay exited\n"}, "fail relay-a was", "void steps.txt has no row after row 6"},
		{"B's gate changed", nil, map[string]string{"after-relay-b": "relay 10 500\nrtpengine 11 510\ngate 9002\n"},
			"holds", "fail relay-b was"},
		{"A drained before it should", nil, map[string]string{"variant": "restart-before-drain"}, "fail A's epoch after the restart: draining true", "void steps.txt has no row after row 6"},
		{"B not back", []ev{{"p1", 10, "register", nil}, {"p1", 20, "stop", nil}, {"p2", 30, "register", nil}, relayBack("p2", 31, "ua", "ea")},
			map[string]string{"log-relay-b.log": holding("ub", "eb") + "[1797794306.163441] INFO: [control] Received command 'ping' from 127.0.0.1:38540\n" + late + "voip-relay run: rtpengine exited: signal: killed\n"},
			"fail relay-b did not connect", "void steps.txt has no row after row 6"},
		{"no restart", []ev{{"p1", 10, "register", nil}}, nil, "void worker-a's record has 1 node processes", "void worker-a's record has 1"},
		{"A unread after", nil, map[string]string{"after-relay-a": ""}, "void no identity-after-relay-a.txt", "void steps.txt has no row after row 6"},
		{"no RTPengine", nil, map[string]string{"before-relay-a": "relay 10 500\ngate 9001\n", "after-relay-a": "relay 10 500\ngate 9001\n"},
			"void 0 rtpengine lines", "void steps.txt has no row after row 6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := restarted
			if tc.record != nil {
				rec = record(tc.record...)
			}
			for i := range rec { // p2 starts at 7.5 s
				rec[i].Realtime = time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC).UnixNano() + rec[i].Boottime*int64(250*time.Millisecond)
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
			writeRestart(t, dir, tc.files)
			ra, err := RestartIdentity(dir, cmp.Or(tc.files["variant"], "main"))
			if err != nil || !first(ra, "x04-a-restart-identity", tc.wantA) {
				t.Errorf("RestartIdentity() = %+v, %v; want %q", ra, err, tc.wantA)
			}
			rb, err := BControl(dir, cmp.Or(tc.files["variant"], "main"))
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
	if o, err := BControl(dir, "main"); err != nil || !first(o, "x04-b-control", "void no node-worker-a-*.log") {
		t.Errorf("BControl() without the node's log = %+v, %v; want void", o, err)
	}
	dir = writeRun(t, otherBoot, nil)
	if o, err := RestartIdentity(dir, "main"); err != nil || !first(o, "x04-a-restart-identity", "void worker-a's record has boots b1 and b2") {
		t.Errorf("RestartIdentity() over two boots = %+v, %v; want void", o, err)
	}
}

// relayBack is the event that node process p accepted the relay that holds
// epoch for claim.
func relayBack(p string, at int64, claim, epoch string) ev {
	return ev{p, at, "relay-connected", map[string]string{"claim": claim, "epoch": epoch}}
}

// late is a line that voip-relay logs after row 9.
const late = `time=2026-12-22T01:00:25.000Z level=INFO msg="draining"` + "\n"

// connected is voip-relay's log line of a connection at ts.
func connected(ts string) string {
	return "time=2026-12-22T01:00:" + ts + `Z level=INFO msg="connected to dra-voip-node"` + "\n"
}

// holding is voip-relay's log line of its epoch.
func holding(claim, epoch string) string {
	return fmt.Sprintf("time=2026-12-22T01:00:03.000Z level=INFO msg=\"holding an epoch\" claim=%s device=b-1 epoch=%s\n", claim, epoch)
}

// writeRestart writes in dir what the driver keeps of a restart whose new
// node process has its first event at 01:00:10.0005 and row 9 at
// 01:00:20, with A draining, and then files, in place of the run's.
func writeRestart(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	db := filepath.Join(dir, "state-restarted.db")
	writeEpoch(t, db, epochA, state.Epoch{ClaimUID: claimA, Draining: state.Draining{Boottime: 5, Source: "ReportDraining"}})
	b, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	var beats strings.Builder
	for s := range 30 {
		fmt.Fprintln(&beats, time.Date(2026, 12, 22, 1, 0, s, 0, time.UTC).UnixNano())
	}
	all := map[string]string{"claims.json": `{"a": "ua", "b": "ub"}`, "state-restarted-again.db": string(b), "heartbeat.txt": beats.String(),
		"steps.txt":       "2026-12-22T01:00:05.000Z row 8\n2026-12-22T01:00:20.000Z row 9\n",
		"log-relay-a.log": connected("01.000") + holding("ua", "ea") + connected("10.000") + late,
		"log-relay-b.log": connected("02.000") + holding("ub", "eb") + connected("20.000") + late}
	maps.Copy(all, files)
	for name, content := range all {
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
	}
}

func TestReconnected(t *testing.T) {
	// The node records B at row 9.
	evs := []ev{{"p1", 10, "register", nil}, {"p2", 30, "register", nil}, relayBack("p2", 31, "ua", "ea"), relayBack("p2", 32, "ub", "eb"), {"p2", 40, "pod-gone", nil}}
	after := map[int64]time.Duration{30: 10*time.Second + 500*time.Microsecond, 31: 12 * time.Second, 32: 20 * time.Second, 33: 20*time.Second + 1, 40: 25 * time.Second}
	// with is the node's record with the events from and up to, but not, to
	// replaced.
	with := func(from, to int, by ...ev) []events.Event {
		r := record(slices.Concat(evs[:from], by, evs[to:])...)
		for i := range r {
			r[i].Realtime = time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC).Add(after[r[i].Boottime]).UnixNano()
		}
		return r
	}
	all, noA, noB, neither := with(0, 0), with(2, 3), with(3, 4), with(2, 4)
	oldB := with(3, 4)
	oldB[0].Kind, oldB[0].Data = "relay-connected", []byte(`{"claim": "ub", "epoch": "eb"}`)
	stall := fmt.Sprintln(time.Date(2026, 12, 22, 1, 0, 9, 0, time.UTC).UnixNano())
	again := record(ev{"p3", 50, "register", nil}, ev{"p3", 60, "pod-gone", nil})
	for i := range again {
		again[i].Realtime = time.Date(2026, 12, 22, 1, 0, 26+i, 0, time.UTC).UnixNano()
	}
	const unseenB = "void the new node process recorded no connection of relay-b's epoch before row 9"
	for _, tc := range []struct {
		name   string
		record []events.Event
		files  map[string]string
		want   string
	}{
		{"both", all, nil, "holds"},
		{"A only before the restart", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + connected("09.999") + late}, "fail relay-a did not connect"},
		{"A not, B's log missing", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + late, "log-relay-b.log": ""}, "fail relay-a did not connect"},
		{"A's log missing, B not", noB, map[string]string{"log-relay-a.log": "", "log-relay-b.log": holding("ub", "eb") + late}, "fail relay-b did not connect"},
		{"A not, no claim of B", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + late, "claims.json": `{"a": "ua"}`}, "fail relay-a did not connect"},
		{"a line of A's cut", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + connected("11.000")[:50] + "\n" + late}, "void relay-a did not connect to the new node process before row 9, but its log has a broken line"},
		{"a line of A's without its time", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + connected("11.000")[9:] + late}, "void relay-a did not connect to the new node process before row 9, but its log has a broken line"},
		{"a line of A's cut before its message", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + connected("11.000")[:40] + "\n" + late}, "void relay-a did not connect to the new node process before row 9, but its log has a broken line"},
		{"A's exit line cut", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + late + "voip-relay run: rtpengine exi"}, "void relay-a did not connect to the new node process before row 9, but its log has a broken line"},
		{"the kubelet's error in A's log", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + late + "unable to retrieve container logs for containerd://1f\n"}, "void relay-a did not connect to the new node process before row 9, but its log has a broken line"},
		{"a restart after row 9 too", append(slices.Clone(all), again...), nil, "holds"},
		{"a restart after row 9 only", append(slices.Clone(all[:1]), again...), nil, "void no relay can be back without a second node process before row 9"},
		{"a restart before row 8 only", all, map[string]string{"steps.txt": "2026-12-22T01:00:11.000Z row 8\n2026-12-22T01:00:20.000Z row 9\n"}, "void worker-a's record or steps.txt does not show that a node process began in row 8"},
		{"A's log cut short", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + connected("09.999")}, "void relay-a did not connect to the new node process before row 9, but its log ends before that"},
		{"B after row 9", noB, map[string]string{"log-relay-b.log": holding("ub", "eb") + connected("20.001")}, "fail relay-b did not connect"},
		{"B not, in a stall", noB, map[string]string{"log-relay-b.log": holding("ub", "eb") + connected("02.000") + late, "heartbeat.txt": stall}, "void relay-b did not connect to the new node process before row 9, but the driver stalled"},
		{"another line at that time", noA, map[string]string{"log-relay-a.log": holding("ua", "ea") + strings.Replace(connected("11.000"), "connected", "draining", 1) + late}, "fail relay-a did not connect"},
		{"only the node has A's", all, map[string]string{"log-relay-a.log": holding("ua", "ea") + late}, "void the new node process recorded a connection of relay-a before row 9, but its log has none"},
		{"no record of A", noA, nil, "void the new node process recorded no connection of relay-a's epoch"},
		{"no record of B", noB, nil, unseenB},
		{"B's by the old process", oldB, nil, unseenB},
		{"another event of B", with(3, 4, ev{"p2", 32, "pod-gone", map[string]string{"claim": "ub", "epoch": "eb"}}), nil, unseenB},
		{"B's of another epoch", with(3, 4, relayBack("p2", 32, "ub", "ea")), nil, unseenB},
		{"another claim's of B's epoch", with(3, 4, relayBack("p2", 32, "ua", "eb")), nil, unseenB},
		{"B's after row 9", with(3, 4, relayBack("p2", 33, "ub", "eb")), nil, unseenB},
		{"B's log without its epoch", all, map[string]string{"log-relay-b.log": connected("20.000") + holding("ua", "ea") + late}, "void relay-b's log does not name the epoch of its claim"},
		{"A's log without its epoch and a connection", all, map[string]string{"log-relay-a.log": late}, "void relay-a's log does not name the epoch of its claim"},
		{"no beat", all, map[string]string{"heartbeat.txt": ""}, "void heartbeat.txt has no beat"},
		{"no claim of B", all, map[string]string{"claims.json": `{"a": "ua"}`}, "void claims.json has no claim of relay-b"},
		{"neither, steps.txt cut", neither, map[string]string{"log-relay-a.log": holding("ua", "ea") + late, "steps.txt": "2026-12-22T01:00:05.000Z row 8\n2026-12-22T01:00:20.000Z row 9\n2026"}, "fail relay-a did not connect"},
		{"steps.txt cut", all, map[string]string{"steps.txt": "2026-12-22T01:00:05.000Z row 8\n2026-12-22T01:00:20.000Z row 9\n2026"}, "void steps.txt:"},
		{"no row 9", all, map[string]string{"steps.txt": "2026-12-22T01:00:05.000Z row 8\n"}, "void steps.txt has no row 9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeRestart(t, dir, tc.files)
			fails, voids, err := reconnected(dir, tc.record)
			if err != nil {
				voids = append(voids, err.Error())
			}
			if o := g1.NewObservation("x", fails, voids); !first(o, "x", tc.want) {
				t.Errorf("reconnected() = %+v, want %q", o, tc.want)
			}
		})
	}
	dir := t.TempDir()
	writeRestart(t, dir, nil)
	if fails, _, err := reconnected(dir, record(ev{"p1", 10, "register", nil}, ev{"p1", 40, "pod-gone", nil})); err == nil || fails != nil {
		t.Errorf("reconnected() with one node process = fails %q, %v; want an error only", fails, err)
	}
	if err := os.Remove(filepath.Join(dir, "log-relay-b.log")); err != nil {
		t.Fatal(err)
	}
	if fails, voids, err := reconnected(dir, all); err != nil || fails != nil || len(voids) != 1 || strings.Contains(voids[0], dir) {
		t.Errorf("reconnected() without relay-b's log = %q, %q, %v; want one void without the path", fails, voids, err)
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
