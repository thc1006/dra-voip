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
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// deleted is a `pod` run on cut's: the driver deleted relay-a's Pod with
// no grace period at 12m, its claim was deleted then too, the heartbeat listed
// relay-a's voip-relay until 21m, and relay-a's Draining block went to
// Quarantined at 22m for UnplannedEnd.
func deleted(t *testing.T) Deleted {
	c := cut(t)
	c.Variant = "pod"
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
		{name: "claim deleted with no deletionTimestamp", change: func(d *Deleted) {
			d.Variant, d.Pods = "claim", d.Pods[:1]
			last := &d.Claims[len(d.Claims)-1]
			last.Type, last.Object.DeletionTimestamp = "DELETED", nil
		}, want: "holds"},
		{name: "pod without the forced delete", change: func(d *Deleted) { d.Pods = d.Pods[:1] }, want: "void"},
		{name: "claim needs no Pod delete", change: func(d *Deleted) { d.Variant, d.Pods = "claim", d.Pods[:1] }, want: "holds"},
		{name: "an unknown variant", change: func(d *Deleted) { d.Variant = "cut" }, want: "void"},
		{name: "relay-a ended before the delete", change: func(d *Deleted) { d.Beats = beating(11 * time.Minute) }, want: "void"},
		{name: "another voip-relay after the delete", change: func(d *Deleted) {
			d.Beats = beating(11 * time.Minute)
			d.Beats[len(d.Beats)-1].Relays = []string{"77"}
		}, want: "void"},
		{name: "the cut not held", change: func(d *Deleted) { d.Whole = false }, want: "void"},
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

func TestF03(t *testing.T) {
	d := deleted(t)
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
	got, err := F03(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []g1.Observation{F03Precondition(d), OwnerNotStopped(d), SchedulerLayer("f03-scheduler-layer", d.Cut), DriverLayer("f03-driver-layer", d.Cut)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("F03() = %+v, want %+v", got, want)
	}
}

func TestOwnerNotStopped(t *testing.T) {
	move := func(seq uint64, d time.Duration, from, to string) events.Event {
		return event(t, seq, d, "block-state", map[string]string{"block": "b1", "from": from, "to": to})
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
		{name: "the RelayEpoch gone", change: func(d *Deleted) {
			end("Draining", "Cleaning", "PlannedEnd")(d)
			d.Epochs = nil
		}, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := deleted(t)
			tt.change(&d)
			if got := OwnerNotStopped(d); got.Result != tt.want {
				t.Errorf("OwnerNotStopped() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}
