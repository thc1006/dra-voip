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

package g2

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// at is e at drainAt plus d.
func at(e events.Event, d time.Duration) events.Event {
	e.Realtime = drainAt.Add(d).UnixNano()
	return e
}

// readyOf is the epoch-ready of claim's epoch on block.
func readyOf(claim, epoch, block string) events.Event {
	b, _ := json.Marshal(map[string]string{"claim": claim, "epoch": epoch, "block": block})
	return events.Event{Kind: "epoch-ready", Data: b}
}

// prepared is a prepare-result of claim with a CDI device.
func prepared(claim string) events.Event {
	b, _ := json.Marshal(map[string]string{"claim": claim, "cdiID": "dra.voip/block=b0"})
	return events.Event{Kind: "prepare-result", Data: b}
}

// epochOf is RelayEpoch name of claim's epoch on block b0.
func epochOf(name, claim, epoch, phase string) v1alpha1.RelayEpoch {
	return v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.RelayEpochSpec{Block: "b0", ClaimUID: claim, Epoch: epoch},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: phase}}}
}

func TestReused(t *testing.T) {
	a, next := epochOf("re-1", "u1", "e1", "Ended"), epochOf("re-2", "u2", "e2", "Registrable")
	passing := func() []events.Event {
		return []events.Event{readyOf("u1", "e1", "b0"), at(moved("b0", "Serving", "Draining"), 0),
			at(moved("b0", "Draining", "Cleaning"), 31*time.Second), at(moved("b0", "Cleaning", "Cooling"), 32*time.Second),
			at(moved("b0", "Cooling", "Available"), 62*time.Second), prepared("u2"), readyOf("u2", "e2", "b0")}
	}
	last := drainAt.Add(31 * time.Second)
	for _, tc := range []struct {
		name   string
		change func(r []events.Event, next *v1alpha1.RelayEpoch, last *time.Time) []events.Event
		want   string // in the error; "" for none
	}{
		{name: "passes", change: func(r []events.Event, _ *v1alpha1.RelayEpoch, _ *time.Time) []events.Event { return r }},
		{name: "ready early", change: func(r []events.Event, _ *v1alpha1.RelayEpoch, _ *time.Time) []events.Event {
			return append(r[:3], append([]events.Event{readyOf("u2", "e2", "b0")}, r[3:]...)...)
		}, want: "epoch e2 was ready on block b0 before the block was Available"},
		{name: "prepared early", change: func(r []events.Event, _ *v1alpha1.RelayEpoch, _ *time.Time) []events.Event {
			return append(r[:2], append([]events.Event{prepared("u2")}, r[2:]...)...)
		}, want: "claim u2 was prepared before block b0 was Available"},
		{name: "packet late in Cooling", change: func(r []events.Event, _ *v1alpha1.RelayEpoch, last *time.Time) []events.Event {
			*last = drainAt.Add(40 * time.Second)
			return r
		}, want: "block b0 was Available at 12:01:12, 22s after its last packet, want 30s or more"},
		{name: "same claim", change: func(r []events.Event, next *v1alpha1.RelayEpoch, _ *time.Time) []events.Event {
			next.Spec.ClaimUID = "u1"
			return r
		}, want: "RelayEpoch re-2 has block b0, Claim UID u1 and epoch e2"},
		{name: "same epoch", change: func(r []events.Event, next *v1alpha1.RelayEpoch, _ *time.Time) []events.Event {
			next.Spec.Epoch = "e1"
			return r
		}, want: "an epoch other than e1"},
		{name: "never ready again", change: func(r []events.Event, _ *v1alpha1.RelayEpoch, _ *time.Time) []events.Event { return r[:6] },
			want: "no epoch-ready of epoch e2 on block b0 after it was Available"},
		{name: "never available", change: func(r []events.Event, _ *v1alpha1.RelayEpoch, _ *time.Time) []events.Event { return r[:4] },
			want: "block b0 never went from Cooling to Available after epoch e1"},
		{name: "no epoch-ready", change: func(r []events.Event, _ *v1alpha1.RelayEpoch, _ *time.Time) []events.Event { return r[1:] },
			want: "no epoch-ready of epoch e1 in the record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, l := next, last
			err := Reused(tc.change(passing(), &n, &l), a, n, l)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Reused() = %v, want %q in it", err, tc.want)
			}
		})
	}
}
