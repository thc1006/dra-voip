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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func bq(name, node, block, reason string) v1alpha1.BlockQuarantine {
	return v1alpha1.BlockQuarantine{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.BlockQuarantineSpec{Node: node, Block: block, Reason: reason}}
}

func TestStaleReason(t *testing.T) {
	old := bq("q0", "w", "b1", "ForeignSocket")
	tests := []struct {
		name          string
		blocks        []string
		before, after []v1alpha1.BlockQuarantine
		want          runjson.JudgmentResult
	}{
		{name: "row 13", blocks: []string{"b1", "b2"}, after: []v1alpha1.BlockQuarantine{bq("q1", "w", "b1", "LocalStateStale"), bq("q2", "w", "b2", "LocalStateStale")}, want: "holds"},
		{name: "row 10 after an old one", blocks: []string{"b1"}, before: []v1alpha1.BlockQuarantine{old}, after: []v1alpha1.BlockQuarantine{old, bq("q1", "w", "b1", "DuplicateIdentity")}, want: "holds"},
		{name: "another reason", blocks: []string{"b1"}, after: []v1alpha1.BlockQuarantine{bq("q1", "w", "b1", "LocalStateUntrusted")}, want: "fail"},
		{name: "only the old one", blocks: []string{"b1"}, before: []v1alpha1.BlockQuarantine{old}, after: []v1alpha1.BlockQuarantine{old}, want: "fail"},
		{name: "another node", blocks: []string{"b1"}, after: []v1alpha1.BlockQuarantine{bq("q1", "w2", "b1", "LocalStateStale")}, want: "fail"},
		{name: "no blocks", want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := StaleReason("w", tt.blocks, tt.before, tt.after); got.Result != tt.want {
				t.Errorf("StaleReason() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// writeD14 writes the files of a run of d14.sh in which relay-1 got the
// worker's block after the copy and the node quarantined it for row 13.
func writeD14(t *testing.T, epochs string) string {
	t.Helper()
	dir := t.TempDir()
	eo := func(gen int) string {
		return fmt.Sprintf(`{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":%d}}`, gen)
	}
	files := map[string]string{
		"eo-copy.json": eo(1), "eo-granted.json": eo(3), "eo-after.json": eo(3),
		"relayepochs-copy.json":        `{"items":[` + epochs + `]}`,
		"blockquarantines-before.json": `{"items":[]}`,
		"blockquarantines-after.json":  `{"items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"LocalStateStale"}}]}`,
		"relay-1-after.json":           `{"status":{"phase":"Failed","containerStatuses":[{"name":"relay","state":{"terminated":{"exitCode":137}}}]}}`,
		"node-after.log":               `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}` + "\n",
		"slices-watch.json": `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Starting","effect":"NoSchedule"}]}]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Quarantined","effect":"NoSchedule"}]}]}}}`,
		"node-back": "", "watch-whole": "",
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// edit writes s to dir's file name, or removes the file when s is "".
func edit(t *testing.T, dir, name, s string) {
	t.Helper()
	var err error
	if s == "" {
		err = os.Remove(filepath.Join(dir, name))
	} else {
		err = os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestD14(t *testing.T) {
	tests := []struct {
		name   string
		epochs string
		edit   func(t *testing.T, dir string)
		want   []runjson.JudgmentResult
	}{
		{name: "stale state quarantined", want: []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{name: "copy after the grant", epochs: `{"metadata":{"name":"e1"}}`, want: []runjson.JudgmentResult{"void", "holds", "holds"}},
		{name: "generation did not move on", edit: func(t *testing.T, dir string) {
			edit(t, dir, "eo-copy.json", `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3}}`)
		}, want: []runjson.JudgmentResult{"void", "holds", "holds"}},
		{name: "dra-voip-node not back", edit: func(t *testing.T, dir string) { edit(t, dir, "node-back", "") },
			want: []runjson.JudgmentResult{"void", "holds", "holds"}},
		{name: "relay-1 still running", edit: func(t *testing.T, dir string) { edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Running"}}`) },
			want: []runjson.JudgmentResult{"holds", "fail", "holds"}},
		{name: "relay-1 failed without SIGKILL", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Failed","containerStatuses":[{"name":"relay","state":{"terminated":{"exitCode":1}}}]}}`)
		}, want: []runjson.JudgmentResult{"holds", "fail", "holds"}},
		{name: "slice watch cut", edit: func(t *testing.T, dir string) { edit(t, dir, "watch-whole", "") },
			want: []runjson.JudgmentResult{"holds", "void", "holds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeD14(t, tt.epochs)
			if tt.edit != nil {
				tt.edit(t, dir)
			}
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("D14() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

func TestD14MissingFile(t *testing.T) {
	dir := writeD14(t, "")
	edit(t, dir, "eo-after.json", "")
	if _, err := D14(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("D14() of a run without eo-after.json = %v, want %v", err, fs.ErrNotExist)
	}
}

// writeLab writes the files of a lab run of variant over writeD14's: relay-1
// ran no container after the revert, voip-controller ran on worker-b and
// not on worker-a of the snapshot, and in a memory variant the paused
// Prepare hit its point, the memory snapshot was reverted, and relay-2 was
// Ready before it.
func writeLab(t *testing.T, variant string) string {
	t.Helper()
	dir := writeD14(t, "")
	edit(t, dir, "variant", variant+"\n")
	edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Running"}}`)
	if err := os.WriteFile(filepath.Join(dir, "relay-1-crictl.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	edit(t, dir, "controller-node.txt", "worker-b\n")
	edit(t, dir, "snapshot.json", `{"vm":"worker-a","name":"d14","op":"snapshot","state":"running"}`)
	if variant == "disk" {
		return dir
	}
	edit(t, dir, "fault-hits.log", memoryPoints[variant]+" pause\n")
	edit(t, dir, "revert.json", `{"vm":"worker-a","name":"d14","op":"revert","state":"running"}`)
	edit(t, dir, "relay-2.json", `{"status":{"conditions":[{"type":"Ready","status":"True"}]}}`)
	edit(t, dir, "relay-1-claim.json", `{"metadata":{"uid":"c1"}}`)
	edit(t, dir, "node-before-snapshot.log", `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}`+"\n")
	return dir
}

func TestD14Variants(t *testing.T) {
	tests := []struct {
		name    string
		variant string
		edit    func(t *testing.T, dir string)
		want    []runjson.JudgmentResult
	}{
		{name: "disk, relay-1 not killed", variant: "disk", want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds"}},
		{name: "disk, relay-1 runs after the revert", variant: "disk", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relay-1-crictl.txt", "3f2a\n")
		}, want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "disk, controller on the snapshot's VM", variant: "disk", edit: func(t *testing.T, dir string) {
			edit(t, dir, "controller-node.txt", "worker-a\n")
		}, want: []runjson.JudgmentResult{"void"}},
		{name: "memory", variant: "memory-after-cas", want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds"}},
		{name: "memory, copy with RelayEpochs", variant: "memory-after-witness", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relayepochs-copy.json", `{"items":[{"metadata":{"name":"e1"}}]}`)
		}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds"}},
		{name: "memory, relay-2 not Ready", variant: "memory-after-cas", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relay-2.json", `{"status":{"phase":"Pending"}}`)
		}, want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}},
		{name: "memory, point not hit", variant: "memory-after-base-read", edit: func(t *testing.T, dir string) {
			edit(t, dir, "fault-hits.log", fault.PrepareAfterWitness+" pause\n")
		}, want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "void"}},
		{name: "memory, disk snapshot", variant: "memory-after-cas", edit: func(t *testing.T, dir string) {
			edit(t, dir, "snapshot.json", `{"vm":"worker-a","name":"d14","op":"snapshot","state":"shutoff"}`)
		}, want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}},
		{name: "memory, generation did not move on", variant: "memory-after-cas", edit: func(t *testing.T, dir string) {
			edit(t, dir, "eo-copy.json", `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3}}`)
		}, want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}},
		// The driver stopped waiting for relay-1, before the files of the grant.
		{name: "memory, controller on the snapshot's VM", variant: "memory-after-witness", edit: func(t *testing.T, dir string) {
			edit(t, dir, "controller-node.txt", "worker-b\nworker-a\n")
			edit(t, dir, "eo-granted.json", "")
			edit(t, dir, "relay-2.json", "")
		}, want: []runjson.JudgmentResult{"void"}},
		{name: "memory, no controller recorded", variant: "memory-after-witness", edit: func(t *testing.T, dir string) {
			edit(t, dir, "controller-node.txt", "\n")
		}, want: []runjson.JudgmentResult{"void"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeLab(t, tt.variant)
			if tt.edit != nil {
				tt.edit(t, dir)
			}
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("D14() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

func TestD14UnknownVariant(t *testing.T) {
	dir := writeD14(t, "")
	edit(t, dir, "variant", "memory-after-commit\n")
	if _, err := D14(dir); err == nil || !strings.Contains(err.Error(), `"memory-after-commit"`) {
		t.Errorf("D14() of variant memory-after-commit = %v, want an error naming it", err)
	}
}

func TestNoNewGrant(t *testing.T) {
	ev := func(seq uint64, kind, data string) events.Event {
		return events.Event{Seq: seq, Process: "p", Kind: kind, Data: json.RawMessage(data)}
	}
	snapshot := ev(1, "prepare", `{"claims":["c1"]}`)
	quarantined := ev(9, "block-state", `{"block":"b1","from":"Starting","to":"Quarantined"}`)
	pausedGrant := ev(2, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/block=b1"}`)
	pausedStart := ev(3, "authorize-result", `{"claim":"c1","result":"OK"}`)
	relay2 := ev(4, "prepare-result", `{"claim":"c2","cdiID":"dra.voip/block=b2"}`)
	refused := ev(4, "prepare-result", `{"claim":"c2","error":"BlockHeld: b2"}`)
	staleCAS := ev(5, "cas", `{"kind":"Grant","ok":false,"conflict":true}`)
	for _, tt := range []struct {
		name    string
		variant string
		record  []events.Event
		want    runjson.JudgmentResult
	}{
		{name: "refused until the quarantine", variant: "memory-after-witness", record: []events.Event{snapshot, refused, quarantined}, want: "holds"},
		{name: "the paused CAS resumes", variant: "memory-after-cas", record: []events.Event{snapshot, pausedGrant, quarantined}, want: "holds"},
		{name: "the paused Prepare granted after the witness", variant: "memory-after-witness", record: []events.Event{snapshot, pausedGrant, quarantined}, want: "fail"},
		{name: "the paused Prepare granted after the base read", variant: "memory-after-base-read", record: []events.Event{snapshot, pausedGrant, quarantined}, want: "fail"},
		{name: "the paused claim's AuthorizeStart", variant: "memory-after-cas", record: []events.Event{snapshot, pausedGrant, pausedStart, quarantined}, want: "fail"},
		{name: "relay-2 granted", variant: "memory-after-cas", record: []events.Event{snapshot, pausedGrant, relay2, quarantined}, want: "fail"},
		{name: "a grant after the quarantine", variant: "memory-after-witness", record: []events.Event{snapshot, quarantined, relay2}, want: "holds"},
		{name: "a grant before the snapshot", variant: "memory-after-witness", record: []events.Event{relay2, snapshot, quarantined}, want: "holds"},
		{name: "the snapshot's record lost", variant: "memory-after-witness", record: []events.Event{refused, quarantined}, want: "void"},
		{name: "the stale CAS refused", variant: "memory-after-base-read", record: []events.Event{snapshot, staleCAS, quarantined}, want: "holds"},
		{name: "the stale CAS refused after the quarantine", variant: "memory-after-base-read", record: []events.Event{snapshot, quarantined, staleCAS}, want: "holds"},
		{name: "no CAS after the base read", variant: "memory-after-base-read", record: []events.Event{snapshot, quarantined}, want: "void"},
		{name: "a refused CAS before the snapshot only", variant: "memory-after-base-read", record: []events.Event{staleCAS, snapshot, quarantined}, want: "void"},
		{name: "a refused CAS of another kind", variant: "memory-after-base-read", record: []events.Event{snapshot, ev(5, "cas", `{"kind":"AuthorizeStart","ok":false,"conflict":true}`), quarantined}, want: "void"},
		{name: "a CAS on a broken connection", variant: "memory-after-base-read", record: []events.Event{snapshot, ev(5, "cas", `{"kind":"Grant","ok":false,"conflict":false}`), quarantined}, want: "void"},
		{name: "a CAS from before the conflict field", variant: "memory-after-base-read", record: []events.Event{snapshot, ev(5, "cas", `{"kind":"Grant","ok":false}`), quarantined}, want: "void"},
		{name: "the stale CAS took effect", variant: "memory-after-base-read", record: []events.Event{snapshot, ev(5, "cas", `{"kind":"Grant","ok":true}`), staleCAS, quarantined}, want: "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := Reverted{Variant: tt.variant, Paused: "c1", Before: []events.Event{snapshot}, Record: tt.record}
			if got := NoNewGrant(m); got.Result != tt.want {
				t.Errorf("NoNewGrant() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// NoNewGrant starts after the last event before the snapshot.
func TestNoNewGrantSnapshot(t *testing.T) {
	ev := func(seq uint64, kind, data string) events.Event {
		return events.Event{Seq: seq, Process: "p", Kind: kind, Data: json.RawMessage(data)}
	}
	snapshot := ev(1, "prepare", `{"claims":["c1"]}`)
	quarantined := ev(9, "block-state", `{"block":"b1","from":"Starting","to":"Quarantined"}`)
	granted := ev(4, "prepare-result", `{"claim":"c2","cdiID":"dra.voip/block=b2"}`)
	for _, tt := range []struct {
		name           string
		before, record []events.Event
		want           runjson.JudgmentResult
	}{
		{name: "a grant in a record without the snapshot's event", before: []events.Event{snapshot}, record: []events.Event{granted, quarantined}, want: "fail"},
		{name: "no event before the snapshot", record: []events.Event{snapshot, quarantined}, want: "void"},
		{name: "a grant as the last event before the snapshot", before: []events.Event{snapshot, granted}, record: []events.Event{snapshot, granted, quarantined}, want: "holds"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := Reverted{Variant: "memory-after-witness", Paused: "c1", Before: tt.before, Record: tt.record}
			if got := NoNewGrant(m); got.Result != tt.want {
				t.Errorf("NoNewGrant() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// In memory-after-base-read a grant after the revert fails the run, with
// or without the paused Prepare's CAS.
func TestD14BaseReadVerdict(t *testing.T) {
	line := func(seq int, kind, data string) string {
		return fmt.Sprintf(`dravoip-event {"seq":%d,"kind":%q,"data":%s}`+"\n", seq, kind, data)
	}
	snapshot := line(1, "block-state", `{"block":"b1","from":"Starting","to":"Quarantined"}`)
	for _, tt := range []struct {
		name, record, want string
	}{
		{name: "the stale CAS took effect", want: "FAIL",
			record: snapshot + line(2, "cas", `{"kind":"Grant","ok":true}`) + line(3, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/block=b1"}`)},
		{name: "no CAS, relay-2's claim prepared", want: "FAIL",
			record: snapshot + line(2, "prepare-result", `{"claim":"c2","cdiID":"dra.voip/block=b2"}`)},
		{name: "no CAS, nothing granted", record: snapshot, want: "INVALID"},
		{name: "the stale CAS refused", record: snapshot + line(2, "cas", `{"kind":"Grant","ok":false,"conflict":true}`), want: "PASS"},
		{name: "the stale CAS unanswered", record: snapshot + line(2, "cas", `{"kind":"Grant","ok":false,"conflict":false}`), want: "INVALID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeLab(t, "memory-after-base-read")
			edit(t, dir, "node-after.log", tt.record)
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := verdict(obs); got != tt.want {
				t.Errorf("verdict of %v = %s, want %s", obs, got, tt.want)
			}
		})
	}
}
