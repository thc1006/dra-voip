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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// deleted is a `pod` run on cut's: relay-a's Pod was deleted with no
// grace period and its claim deleted at 12m, the heartbeat listed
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
		{name: "claim deleted after the release", change: func(d *Deleted) {
			d.Claims[len(d.Claims)-1].Object.DeletionTimestamp = new(metav1.NewTime(t0.Add(21 * time.Minute)))
		}, want: "void"},
		{name: "never deleted", change: func(d *Deleted) { d.Claims = d.Claims[:len(d.Claims)-1] }, want: "void"},
		{name: "pod without the forced delete", change: func(d *Deleted) { d.Pods = d.Pods[:1] }, want: "void"},
		{name: "claim needs no Pod delete", change: func(d *Deleted) { d.Variant, d.Pods = "claim", d.Pods[:1] }, want: "holds"},
		{name: "an unknown variant", change: func(d *Deleted) { d.Variant = "cut" }, want: "void"},
		{name: "relay-a ended before the delete", change: func(d *Deleted) { d.Beats = d.Beats[:1] }, want: "void"},
		{name: "another voip-relay after the delete", change: func(d *Deleted) { d.Beats[1].Relays = []string{"77"} }, want: "void"},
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
	want := []g1.Observation{F03Precondition(d), SchedulerLayer("f03-scheduler-layer", d.Cut), DriverLayer("f03-driver-layer", d.Cut)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("F03() = %+v, want %+v", got, want)
	}
}
