//go:build !dravoip_faults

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

package fault

import "testing"

func TestPointNoTag(t *testing.T) {
	data := []byte{1}
	// Reading faults.json would allocate.
	allocs := testing.AllocsPerRun(100, func() {
		SetDir("/nonexistent")
		if Point(PrepareAfterCAS) != nil || PointData(PrepareReadback, data) != nil || PointCall(JournalWrite, "offer", "c1") != nil || !Released(GateOwnDeleteHeld) {
			t.Fatal("a point failed without the dravoip_faults tag")
		}
	})
	if allocs != 0 || data[0] != 1 {
		t.Errorf("%v allocations, data %v", allocs, data)
	}
}
