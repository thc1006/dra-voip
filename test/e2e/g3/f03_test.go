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
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// deleted is a `pod` run on cut's: the driver deleted relay-a's Pod with
// no grace period at 12m, its claim was deleted then too, the heartbeat
// listed relay-a's voip-relay until 21m, and relay-a's block, Serving from
// 2m, went from Draining to Quarantined at 22m for UnplannedEnd.
func deleted(t *testing.T) Deleted {
	c := cut(t)
	c.Variant = "pod"
	c.Record[0] = event(t, 1, 2*time.Minute, "block-state", map[string]string{"block": "b1", "from": "Starting", "to": "Serving"})
	forced := c.RelayA
	forced.DeletionTimestamp, forced.DeletionGracePeriodSeconds = new(metav1.NewTime(t0.Add(12*time.Minute))), new(int64(0))
	gone := holding("ca")
	gone.DeletionTimestamp = new(metav1.NewTime(t0.Add(12 * time.Minute)))
	c.Pods = append(c.Pods[:1], got(12*time.Minute, forced))
	c.Claims = append(c.Claims, got(12*time.Minute, gone))
	c.Steps["variant-step"] = t0.Add(12 * time.Minute)
	ended := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "ca", Epoch: "e1"}, Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{EndReason: "UnplannedEnd"}}}
	return Deleted{
		Cut:         c,
		Epochs:      []Seen[v1alpha1.RelayEpoch]{got(-time.Hour, v1alpha1.RelayEpoch{Spec: ended.Spec}), got(23*time.Minute, ended)},
		Quarantines: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Epochs: []string{"e1"}, Reason: "UnplannedEnd"}}},
	}
}

func TestF03Precondition(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*Deleted)
		want   runjson.JudgmentResult
	}{
		{name: "deleted in the cut", change: func(*Deleted) {}, want: "holds"},
		{name: "pod with the claim deleted after the release", change: func(d *Deleted) {
			d.Claims[len(d.Claims)-1].Object.DeletionTimestamp = new(metav1.NewTime(t0.Add(21 * time.Minute)))
		}, want: "holds"},
		{name: "pod without the driver's mark", change: func(d *Deleted) { delete(d.Steps, "variant-step") }, want: "void"},
		{name: "pod marked after the release", change: func(d *Deleted) { d.Steps["variant-step"] = t0.Add(21 * time.Minute) }, want: "void"},
		{name: "claim deleted after the release", change: func(d *Deleted) {
			d.Variant, d.Pods = "claim", d.Pods[:1]
			d.Claims[len(d.Claims)-1].Object.DeletionTimestamp = new(metav1.NewTime(t0.Add(21 * time.Minute)))
		}, want: "void"},
		{name: "claim never deleted", change: func(d *Deleted) {
			d.Variant, d.Pods, d.Claims = "claim", d.Pods[:1], d.Claims[:len(d.Claims)-1]
		}, want: "void"},
		{name: "pod's forced delete not seen, a watch stopped", change: func(d *Deleted) { d.Whole, d.Pods = false, d.Pods[:1] }, want: "holds"},
		{name: "claim not seen deleted, a watch stopped", change: func(d *Deleted) {
			d.Whole, d.Variant, d.Pods, d.Claims = false, "claim", d.Pods[:1], d.Claims[:len(d.Claims)-1]
		}, want: "holds"},
		{name: "claim deleted with no deletionTimestamp", change: func(d *Deleted) {
			d.Variant, d.Pods = "claim", d.Pods[:1]
			last := &d.Claims[len(d.Claims)-1]
			last.Type, last.Object.DeletionTimestamp = "DELETED", nil
		}, want: "holds"},
		{name: "pod without the forced delete", change: func(d *Deleted) { d.Pods = d.Pods[:1] }, want: "void"},
		{name: "claim needs no Pod delete", change: func(d *Deleted) { d.Variant, d.Pods = "claim", d.Pods[:1] }, want: "holds"},
		{name: "an unknown variant", change: func(d *Deleted) { d.Variant = "cut" }, want: "void"},
		{name: "the cut not held", change: func(d *Deleted) { d.Injections = d.Injections[:2] }, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := deleted(t)
			tt.change(&d)
			if got := F03Precondition(d); got.Result != tt.want {
				t.Errorf("F03Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// writeDeleted writes d as F03's driver leaves its files, and returns their
// directory.
func writeDeleted(t *testing.T, d Deleted) string {
	t.Helper()
	dir := t.TempDir()
	writeCut(t, dir, d.Cut)
	b, err := json.Marshal(v1alpha1.BlockQuarantineList{Items: d.Quarantines})
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"relayepochs-watch.json": seenFile(t, d.Epochs), "bq-after.json": b} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestF03(t *testing.T) {
	d := deleted(t)
	d.Whole = false
	got, err := F03(writeDeleted(t, d))
	if err != nil {
		t.Fatal(err)
	}
	want := []g1.Observation{F03Precondition(d), OwnerNotStopped(d), SchedulerLayer("f03-scheduler-layer", d.Cut), DriverLayer("f03-driver-layer", d.Cut),
		WholeRecords("f03-records", d.Cut)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("F03() = %+v, want %+v", got, want)
	}
}

// relay-a stopped by 21m, and its end is not on record.
func TestF03NoEnd(t *testing.T) {
	end := func(at time.Duration) func(*Deleted) {
		return func(d *Deleted) {
			d.Record = append(d.Record, event(t, 2, at, "block-state", map[string]string{"block": "b1", "from": "Draining", "to": "Quarantined"}))
		}
	}
	// ready makes the Node Ready again only at 22m, after relay-a stopped.
	ready := func(d *Deleted) {
		d.Nodes[len(d.Nodes)-1] = nodeReady(corev1.ConditionTrue, 22*time.Minute)
	}
	const by = 31*time.Minute + 10*time.Second // 600 s after the first heartbeat without relay-a
	for _, tt := range []struct {
		name   string
		change func(*Deleted)
		want   runjson.JudgmentResult
		lacks  string
	}{
		{"not on record", func(*Deleted) {}, "fail", ""},
		{"on record after 600 s", end(by), "holds", ""},
		{"on record a millisecond later", end(by + time.Millisecond), "fail", ""},
		{"on record after 600 s from the Node's Ready", func(d *Deleted) { ready(d); end(32 * time.Minute)(d) }, "holds", ""},
		{"on record a millisecond later, from the Node's Ready", func(d *Deleted) { ready(d); end(32*time.Minute + time.Millisecond)(d) }, "fail", ""},
		{"one heartbeat after relay-a's end", func(d *Deleted) {
			d.Beats = slices.DeleteFunc(d.Beats, func(b Beat) bool { return b.At.After(t0.Add(21*time.Minute + 10*time.Second)) })
		}, "void", "only one heartbeat"},
		{"the second heartbeat after relay-a's end without the PIDs", func(d *Deleted) {
			d.Beats[slices.IndexFunc(d.Beats, func(b Beat) bool { return len(b.Relays) == 0 })+1].Failed = true
		}, "void", "only one heartbeat"},
		{"the second heartbeat after relay-a's end 20 s later", func(d *Deleted) {
			i := slices.IndexFunc(d.Beats, func(b Beat) bool { return len(b.Relays) == 0 })
			d.Beats = slices.Delete(d.Beats, i+1, i+2)
		}, "void", "only one heartbeat"},
		{"log read after 9 min, pod", func(d *Deleted) { d.Steps["collect"] = t0.Add(30 * time.Minute) }, "void", "the pod variant does not wait"},
		{"log read after 9 min, claim", func(d *Deleted) {
			d.Variant, d.Steps["collect"] = "claim", t0.Add(30*time.Minute)
		}, "void", "was read at"},
		{"on record after 11 min, Node not Ready for a while", func(d *Deleted) {
			end(32 * time.Minute)(d)
			d.Nodes = append(d.Nodes, nodeReady(corev1.ConditionUnknown, 25*time.Minute), nodeReady(corev1.ConditionTrue, 26*time.Minute))
		}, "void", "was not Ready"},
		{"no mark of when the log was read", func(d *Deleted) { delete(d.Steps, "collect") }, "void", "did not mark"},
		{"log cut", func(d *Deleted) { d.Torn = true }, "void", "is cut"},
		{"a watch ended", func(d *Deleted) { d.Whole = false }, "void", "a watch did not run"},
		{"dra-voip-node restarted, no log of it", func(d *Deleted) {
			d.NodePods = append(d.NodePods, got(25*time.Minute, nodePod(24*time.Minute)))
		}, "void", "started 1 times"},
		{"dra-voip-node restarted, both logs whole", func(d *Deleted) {
			second := event(t, 1, 24*time.Minute+time.Second, "lock", nil)
			second.Process = "second"
			d.Record = append(d.Record, event(t, 2, 23*time.Minute, "stop", nil), second)
			d.NodePods = append(d.NodePods, got(25*time.Minute, nodePod(24*time.Minute)))
		}, "void", "was not seen running"},
		{"dra-voip-node not running for a while", func(d *Deleted) {
			d.NodePods = append(d.NodePods, got(25*time.Minute, nodePod()), got(26*time.Minute, nodePod(-time.Hour)))
		}, "void", "was not seen running"},
		{"dra-voip-node not running before", func(d *Deleted) { d.NodePods[0] = got(-time.Hour, nodePod()) }, "void", "was not seen running"},
		{"dra-voip-node not running once the log was read", func(d *Deleted) {
			d.NodePods = append(d.NodePods, got(33*time.Minute, nodePod()))
		}, "fail", ""},
		{"Node not Ready for a while", func(d *Deleted) {
			d.Nodes = append(d.Nodes, nodeReady(corev1.ConditionUnknown, 25*time.Minute), nodeReady(corev1.ConditionTrue, 26*time.Minute))
		}, "void", "was not Ready"},
		{"heartbeat stopped with relay-a", func(d *Deleted) {
			d.Beats = slices.DeleteFunc(d.Beats, func(b Beat) bool { return len(b.Relays) == 0 })
		}, "void", "still listed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := deleted(t)
			d.Record, d.Steps["collect"] = d.Record[:1], t0.Add(32*time.Minute+30*time.Second)
			d.Nodes = append(d.Nodes, nodeReady(corev1.ConditionTrue, 20*time.Minute+40*time.Second))
			tt.change(&d)
			got := OwnerNotStopped(d)
			if got.Result != tt.want || !strings.Contains(fmt.Sprint(got.Reasons), tt.lacks) {
				t.Errorf("OwnerNotStopped() = %s %q, want %s with %q", got.Result, got.Reasons, tt.want, tt.lacks)
			}
		})
	}
}

func TestOwnerNotStopped(t *testing.T) {
	move := func(seq uint64, d time.Duration, from, to string) events.Event {
		return event(t, seq, d, "block-state", map[string]string{"block": "b1", "from": from, "to": to})
	}
	// granted is the grant of the block to relay-a's claim.
	granted := func(seq uint64, d time.Duration) events.Event {
		return event(t, seq, d, "prepare-result", map[string]string{"claim": "ca", "cdiID": "dra.voip/block=b1"})
	}
	// end replaces the end at 22m with a move from from to to, for
	// reason as the RelayEpoch and the BlockQuarantine give it.
	end := func(from, to, reason string) func(*Deleted) {
		return func(d *Deleted) {
			d.Record[1] = move(2, 22*time.Minute, from, to)
			d.Epochs[1].Object.Status.Node.EndReason, d.Quarantines[0].Spec.Reason = reason, reason
			if to == "Cleaning" {
				d.Record = d.Record[:3]
			}
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*Deleted)
		want   runjson.JudgmentResult
	}{
		{name: "Draining, unplanned end", change: func(*Deleted) {}, want: "holds"},
		{name: "Serving, unplanned end", change: end("Serving", "Quarantined", "UnplannedEnd"), want: "holds"},
		{name: "Serving across a boot", change: end("Serving", "Quarantined", "BootChange"), want: "holds"},
		{name: "Draining, contradicted report", change: end("Draining", "Quarantined", "DrainReportConflict"), want: "holds"},
		{name: "Draining, planned end", change: end("Draining", "Cleaning", "PlannedEnd"), want: "holds"},
		{name: "Starting, relay ended", change: end("Starting", "Cleaning", "RelayEnded"), want: "holds"},
		{name: "Starting across a boot", change: end("Starting", "Quarantined", "StartingAcrossBoot"), want: "holds"},
		{name: "Serving to Cleaning", change: end("Serving", "Cleaning", "PlannedEnd"), want: "fail"},
		{name: "Draining, planned end with a wrong reason", change: end("Draining", "Cleaning", "RelayEnded"), want: "fail"},
		{name: "Draining after a drain report", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, move(5, 15*time.Minute, "Serving", "Draining"))
		}, want: "holds"},
		{name: "Draining without a drain report", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, move(5, 15*time.Minute, "Starting", "Draining"))
		}, want: "fail"},
		{name: "Cleaning on the Unprepare before the end", change: func(d *Deleted) {
			d.Record = append(d.Record[:1], event(t, 5, 20*time.Minute, "unprepare", map[string][]string{"claims": {"ca"}}), move(6, 20*time.Minute, "Serving", "Cleaning"))
		}, want: "fail"},
		{name: "another claim prepared before the end", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, event(t, 5, 15*time.Minute, "prepare-result", map[string]string{"claim": "cx", "cdiID": "dra.voip/block=b1"}))
		}, want: "fail"},
		{name: "another claim authorized before the end", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, event(t, 5, 15*time.Minute, "authorize-result", map[string]string{"claim": "cx", "result": "OK"}))
		}, want: "fail"},
		{name: "Available straight from Cleaning", change: func(d *Deleted) {
			d.Record = append(d.Record, move(5, 26*time.Minute, "Cleaning", "Available"))
		}, want: "fail"},
		{name: "the block added to the record", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 0, move(5, time.Minute, "", "Available"), granted(6, 90*time.Second))
		}, want: "holds"},
		{name: "the block added to the record, later Available straight from Quarantined", change: func(d *Deleted) {
			d.Record = append([]events.Event{move(5, time.Minute, "", "Available")}, d.Record[0], d.Record[1], move(6, 23*time.Minute, "Quarantined", "Available"))
		}, want: "fail"},
		{name: "the block added again after relay-a's end", change: func(d *Deleted) {
			d.Record = append(d.Record, move(5, 26*time.Minute, "", "Available"))
		}, want: "fail"},
		{name: "Available after Cooling", change: func(d *Deleted) {
			d.Record = append(d.Record, move(5, 26*time.Minute, "Cleaning", "Cooling"), move(6, 27*time.Minute, "Cooling", "Available"))
		}, want: "holds"},
		{name: "published untainted before the end", change: func(d *Deleted) { d.Slices = append(d.Slices, published(13*time.Minute)) }, want: "fail"},
		{name: "relay-a has not ended", change: func(d *Deleted) { d.Record = d.Record[:1] }, want: "void"},
		{name: "claim deleted with no deletionTimestamp", change: func(d *Deleted) {
			d.Variant = "claim"
			last := &d.Claims[len(d.Claims)-1]
			last.Type, last.Object.DeletionTimestamp = "DELETED", nil
		}, want: "holds"},
		{name: "another claim prepared before relay-a's claim was deleted", change: func(d *Deleted) {
			d.Claims[len(d.Claims)-1].Object.DeletionTimestamp = new(metav1.NewTime(t0.Add(20 * time.Minute)))
			d.Record = slices.Insert(d.Record, 1, event(t, 5, 15*time.Minute, "prepare-result", map[string]string{"claim": "cx", "cdiID": "dra.voip/block=b1"}))
		}, want: "fail"},
		{name: "pod without the driver's mark", change: func(d *Deleted) {
			delete(d.Steps, "variant-step")
			d.Record = slices.Insert(d.Record, 0, event(t, 5, time.Minute, "prepare-result", map[string]string{"claim": "cx", "cdiID": "dra.voip/block=b1"}))
		}, want: "void"},
		{name: "claim never seen deleted", change: func(d *Deleted) {
			d.Variant, d.Claims = "claim", d.Claims[:len(d.Claims)-1]
			d.Record = slices.Insert(d.Record, 0, event(t, 5, time.Minute, "prepare-result", map[string]string{"claim": "cx", "cdiID": "dra.voip/block=b1"}))
		}, want: "void"},
		{name: "an allowed end while relay-a ran", change: func(d *Deleted) { d.Record[1] = move(2, 20*time.Minute, "Draining", "Quarantined") }, want: "fail"},
		{name: "relay-a ended before the delete", change: func(d *Deleted) { d.Beats = beating(11 * time.Minute) }, want: "void"},
		{name: "another voip-relay after the delete", change: func(d *Deleted) {
			d.Beats = beating(11 * time.Minute)
			d.Beats[len(d.Beats)-1].Relays = []string{"77"}
		}, want: "void"},
		{name: "Quarantined before the delete, relay-a not listed after it", change: func(d *Deleted) {
			d.Beats, d.Record[1] = beating(11*time.Minute), move(2, 11*time.Minute+30*time.Second, "Serving", "Quarantined")
		}, want: "void"},
		{name: "Available without Cleaning, Quarantined before the delete", change: func(d *Deleted) {
			d.Beats = nil
			d.Record = []events.Event{move(2, 11*time.Minute, "Serving", "Quarantined"), move(3, 13*time.Minute, "Quarantined", "Available")}
		}, want: "fail"},
		{name: "Cleaning before the delete", change: func(d *Deleted) {
			d.Beats = nil
			d.Record = []events.Event{move(2, 11*time.Minute, "Quarantined", "Cleaning"), move(3, 13*time.Minute, "Cleaning", "Cooling"), move(4, 14*time.Minute, "Cooling", "Available")}
		}, want: "void"},
		{name: "Cooling before the delete", change: func(d *Deleted) {
			d.Beats = nil
			d.Record = []events.Event{move(2, 11*time.Minute, "Cleaning", "Cooling"), move(3, 13*time.Minute, "Cooling", "Available")}
		}, want: "void"},
		{name: "Quarantined before the delete, relay-a listed after it", change: func(d *Deleted) {
			d.Record = []events.Event{d.Record[0], move(2, 11*time.Minute, "Serving", "Quarantined")}
		}, want: "fail"},
		{name: "Prepared before the delete", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, move(5, 8*time.Minute, "Available", "Prepared"), granted(8, 8*time.Minute), move(6, 13*time.Minute, "Prepared", "Starting"), move(7, 14*time.Minute, "Starting", "Serving"))
		}, want: "holds"},
		{name: "given to another claim before the delete, relay-a listed throughout", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, move(5, 10*time.Minute+30*time.Second, "Serving", "Cleaning"), move(6, 10*time.Minute+40*time.Second, "Cleaning", "Cooling"),
				move(7, 11*time.Minute+10*time.Second, "Cooling", "Available"), move(8, 11*time.Minute+20*time.Second, "Available", "Prepared"),
				move(9, 11*time.Minute+30*time.Second, "Prepared", "Starting"), move(10, 11*time.Minute+40*time.Second, "Starting", "Serving"))
		}, want: "fail"},
		{name: "Available before the delete, its end not in the record", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, move(5, 11*time.Minute, "Available", "Starting"))
		}, want: "fail"},
		{name: "Serving before the delete", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, move(8, 150*time.Second, "Cooling", "Available"), move(5, 3*time.Minute, "Available", "Starting"),
				granted(7, 3*time.Minute), move(6, 4*time.Minute, "Starting", "Serving"))
		}, want: "holds"},
		{name: "Serving before the delete, no grant to relay-a", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, move(8, 150*time.Second, "Cooling", "Available"), move(5, 3*time.Minute, "Available", "Starting"), move(6, 4*time.Minute, "Starting", "Serving"))
		}, want: "void"},
		{name: "Cleaning before the delete, relay-a listed for a minute after it", change: func(d *Deleted) {
			d.Beats = beating(11*time.Minute + 30*time.Second)
			d.Record = []events.Event{d.Record[0], move(2, 10*time.Minute+30*time.Second, "Serving", "Cleaning")}
		}, want: "fail"},
		{name: "Quarantined, then Cleaning, relay-a listed between them", change: func(d *Deleted) {
			d.Beats = beating(10*time.Minute + 40*time.Second)
			d.Record = []events.Event{d.Record[0], move(2, 10*time.Minute+30*time.Second, "Serving", "Quarantined"), move(3, 11*time.Minute, "Quarantined", "Cleaning")}
		}, want: "fail"},
		{name: "each leaving before the delete, relay-a listed after the first only", change: func(d *Deleted) {
			d.Beats = beating(10*time.Minute + 50*time.Second)
			d.Beats[len(d.Beats)-1].Relays = []string{"77"}
			d.Record = []events.Event{d.Record[0], move(2, 10*time.Minute+30*time.Second, "Serving", "Cleaning"), move(3, 10*time.Minute+40*time.Second, "Cleaning", "Cooling"),
				move(4, 10*time.Minute+50*time.Second, "Cooling", "Available"), move(5, 11*time.Minute, "Available", "Starting"), move(6, 11*time.Minute+15*time.Second, "Starting", "Cleaning")}
		}, want: "fail"},
		{name: "Quarantined at the delete, relay-a listed only after it left", change: func(d *Deleted) {
			for i, b := range d.Beats {
				if b.At.Before(t0.Add(10*time.Minute + 40*time.Second)) {
					d.Beats[i].Relays, d.Beats[i].Failed = nil, true
				}
			}
			d.Record = []events.Event{d.Record[0], move(2, 10*time.Minute+30*time.Second, "Serving", "Quarantined")}
		}, want: "void"},
		{name: "Quarantined before the delete, relay-a last listed half a second later", change: func(d *Deleted) {
			d.Beats = beating(11 * time.Minute)
			d.Record = []events.Event{d.Record[0], move(2, 11*time.Minute-500*time.Millisecond, "Serving", "Quarantined")}
		}, want: "void"},
		{name: "Quarantined before the delete, relay-a last listed 2 s later", change: func(d *Deleted) {
			d.Beats = beating(11 * time.Minute)
			d.Record = []events.Event{d.Record[0], move(2, 11*time.Minute-2*time.Second, "Serving", "Quarantined")}
		}, want: "fail"},
		{name: "Cleaning before the delete, relay-a last listed half a second later", change: func(d *Deleted) {
			d.Beats = beating(11 * time.Minute)
			d.Record = []events.Event{d.Record[0], move(2, 11*time.Minute-500*time.Millisecond, "Serving", "Cleaning")}
		}, want: "fail"},
		{name: "Quarantined after the delete, relay-a last listed half a second later", change: func(d *Deleted) {
			d.Record[1] = move(2, 21*time.Minute-500*time.Millisecond, "Draining", "Quarantined")
		}, want: "holds"},
		{name: "relay-a's block given to another relay before the delete", change: func(d *Deleted) {
			d.Record = slices.Insert(d.Record, 1, granted(5, 9*time.Minute),
				move(6, 9*time.Minute+12*time.Second, "Draining", "Cleaning"), move(7, 9*time.Minute+20*time.Second, "Available", "Prepared"), move(8, 9*time.Minute+30*time.Second, "Prepared", "Draining"))
			for i, b := range d.Beats {
				if b.At.Before(t0.Add(9*time.Minute + 20*time.Second)) {
					d.Beats[i].Relays = []string{"40"}
				}
			}
		}, want: "void"},
		{name: "the record starts after the delete, relay-a ended before it", change: func(d *Deleted) {
			end("Draining", "Cleaning", "PlannedEnd")(d)
			d.Beats = beating(11 * time.Minute)
			d.Slices = append(d.Slices, published(14*time.Minute+time.Second))
			d.Record = []events.Event{move(2, 13*time.Minute, "Cleaning", "Cooling"), move(3, 14*time.Minute, "Cooling", "Available"),
				event(t, 4, 15*time.Minute, "prepare-result", map[string]string{"claim": "cx", "cdiID": "dra.voip/block=b1"})}
		}, want: "void"},
		{name: "the record starts after the delete, Available straight from Quarantined", change: func(d *Deleted) {
			d.Record = append(d.Record[1:2], move(5, 23*time.Minute, "Quarantined", "Available"))
		}, want: "fail"},
		{name: "the record starts after the delete, relay-a's end in it", change: func(d *Deleted) { d.Record = d.Record[1:] }, want: "void"},
		{name: "the record starts after the delete, the end while relay-a ran", change: func(d *Deleted) {
			d.Record = []events.Event{move(2, 13*time.Minute, "Draining", "Quarantined")}
		}, want: "fail"},
		{name: "the record starts after the delete, published untainted while relay-a ran", change: func(d *Deleted) {
			d.Record, d.Slices = d.Record[1:], append(d.Slices, published(13*time.Minute))
		}, want: "fail"},
		{name: "listed from after the cut, before the delete", change: func(d *Deleted) {
			for i := range d.Beats[:12] {
				d.Beats[i].Relays = nil
			}
		}, want: "holds"},
		{name: "not listed before the delete", change: func(d *Deleted) {
			for i := range d.Beats[:18] {
				d.Beats[i].Relays = nil
			}
		}, want: "void"},
		{name: "the RelayEpoch gone", change: func(d *Deleted) {
			end("Draining", "Cleaning", "PlannedEnd")(d)
			d.Epochs = nil
		}, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := deleted(t)
			tt.change(&d)
			numbered(d.Record)
			if got := OwnerNotStopped(d); got.Result != tt.want {
				t.Errorf("OwnerNotStopped() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// Events that dra-voip-node's record lacks void the observation, and what
// shows a violation without them still fails it.
func TestF03RecordNotWhole(t *testing.T) {
	prepared := func(d time.Duration) events.Event {
		return event(t, 0, d, "prepare-result", map[string]string{"claim": "cx", "cdiID": "dra.voip/block=b1"})
	}
	for _, tt := range []struct {
		name  string
		added events.Event // after the block began Serving
		gap   int          // of the record's event that comes after the gap
		want  runjson.JudgmentResult
	}{
		{"no gap", event(t, 0, 3*time.Minute, "external-lock", nil), 0, "holds"},
		{"a gap before the delete", event(t, 0, 11*time.Minute, "external-lock", nil), 1, "void"},
		{"a gap after relay-a's end", event(t, 0, 3*time.Minute, "external-lock", nil), 4, "void"},
		{"another claim prepared after a gap, once relay-a was not listed", prepared(21*time.Minute + 30*time.Second), 1, "void"},
		{"another claim prepared after a gap, while relay-a ran", prepared(20 * time.Minute), 1, "fail"},
		{"Available without Cooling after a gap", event(t, 0, 26*time.Minute, "block-state", map[string]string{"block": "b1", "from": "Quarantined", "to": "Available"}), 1, "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := deleted(t)
			d.Record = slices.Insert(d.Record, 1, tt.added)
			numbered(d.Record)
			for i := range d.Record[tt.gap:] {
				d.Record[tt.gap+i].Seq += 3
			}
			if got := OwnerNotStopped(d); got.Result != tt.want {
				t.Errorf("OwnerNotStopped() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}
