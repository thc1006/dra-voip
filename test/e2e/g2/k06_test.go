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
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// numbered returns events of kind and data, numbered from 1.
func numbered(kindData ...string) []events.Event {
	var out []events.Event
	for i := 0; i < len(kindData); i += 2 {
		out = append(out, events.Event{Seq: uint64(i/2 + 1), Kind: kindData[i], Data: json.RawMessage(kindData[i+1])})
	}
	return out
}

// slicePool returns a version of a slice of pool with device b1,
// tainted with state if not empty.
func slicePool(pool, version, state string) resourceapi.ResourceSlice {
	d := resourceapi.Device{Name: "b1"}
	if state != "" {
		d.Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: state, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
	}
	return resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "s1", ResourceVersion: version},
		Spec: resourceapi.ResourceSliceSpec{Pool: resourceapi.ResourcePool{Name: pool}, Devices: []resourceapi.Device{d}}}
}

// secondStart returns a second start of claim c1's relay on block b1
// that holds: its RTPengine killed, the new voip-relay refused, b1
// Quarantined and its slice tainted.
func secondStart() SecondStart {
	claim := resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{UID: "c1"}}
	claim.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
		Results: []resourceapi.DeviceRequestAllocationResult{{Pool: "w1", Device: "b1"}}}}
	r := numbered("authorize-result", `{"claim":"c1","result":"OK","epoch":"e1"}`, "block-state", `{"block":"b1","from":"Starting","to":"Serving"}`,
		"block-state", `{"block":"b1","from":"Serving","to":"Quarantined"}`, "authorize-result", `{"claim":"c1","result":"AlreadyAuthorized"}`)
	return SecondStart{Claim: claim, Killed: Process{PID: 40, Ticks: 100, Comm: "rtpengine"},
		Samples: []Process{{PID: 30, Ticks: 90, Comm: "voip-relay"}, {PID: 40, Ticks: 100, Comm: "rtpengine"}, {PID: 50, Ticks: 300, Comm: "voip-relay"}},
		Record:  r, Mark: r[1],
		Epochs:      []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c1"}}, {Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c2"}}},
		Quarantines: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "UnplannedEnd"}}},
		Slices:      []resourceapi.ResourceSlice{slicePool("w1", "1", ""), slicePool("w1", "2", "Quarantined"), slicePool("w1", "3", "Quarantined")},
		Whole:       true, SampledUntil: time.Unix(200, 0), WindowEnd: time.Unix(190, 0)}
}

func TestSecondStartAs(t *testing.T) {
	add := func(s *SecondStart, kind, data string) {
		s.Record = append(s.Record, events.Event{Seq: uint64(len(s.Record) + 1), Kind: kind, Data: json.RawMessage(data)})
	}
	for _, tc := range []struct {
		name   string
		change func(*SecondStart)
		want   runjson.JudgmentResult
	}{
		{"refused and quarantined", func(*SecondStart) {}, "holds"},
		{"no refusal", func(s *SecondStart) { s.Record = s.Record[:3] }, "void"},
		{"record with a gap", func(s *SecondStart) { s.Record = s.Record[1:] }, "void"},
		{"second start authorized", func(s *SecondStart) { add(s, "authorize-result", `{"claim":"c1","result":"OK","epoch":"e2"}`) }, "fail"},
		{"another refusal", func(s *SecondStart) { add(s, "authorize-result", `{"claim":"c1","result":"SocketConflict"}`) }, "fail"},
		{"out of Quarantined", func(s *SecondStart) { add(s, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`) }, "fail"},
		{"never quarantined", func(s *SecondStart) { s.Record[2].Data = json.RawMessage(`{"block":"b0","to":"Quarantined"}`) }, "fail"},
		{"no BlockQuarantine", func(s *SecondStart) { s.Quarantines[0].Spec.Reason = "ForeignSocket" }, "fail"},
		{"two RelayEpochs", func(s *SecondStart) { s.Epochs[1].Spec.ClaimUID = "c1" }, "fail"},
		{"RTPengine started again", func(s *SecondStart) { s.Samples = append(s.Samples, Process{PID: 60, Ticks: 310, Comm: "rtpengine"}) }, "fail"},
		{"taint lost", func(s *SecondStart) { s.Slices = append(s.Slices, slicePool("w1", "4", "")) }, "fail"},
		{"never tainted", func(s *SecondStart) { s.Slices = s.Slices[:1] }, "fail"},
		{"another pool's device", func(s *SecondStart) { s.Slices = append(s.Slices, slicePool("w2", "4", "")) }, "holds"},
		{"watch broke untainted", func(s *SecondStart) { s.Slices, s.Whole = s.Slices[:1], false }, "void"},
		{"watch broke after the taint", func(s *SecondStart) { s.Whole = false }, "void"},
		{"samples ended before the window", func(s *SecondStart) { s.SampledUntil = time.Unix(150, 0) }, "void"},
		{"another claim authorized", func(s *SecondStart) { add(s, "authorize-result", `{"claim":"c2","result":"OK","epoch":"e9"}`) }, "holds"},
		{"another block leaves Quarantined", func(s *SecondStart) { add(s, "block-state", `{"block":"b0","from":"Quarantined","to":"Cleaning"}`) }, "holds"},
	} {
		s := secondStart()
		tc.change(&s)
		if o := SecondStartAs("k06-second-start", s); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
