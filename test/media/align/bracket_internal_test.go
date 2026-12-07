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

package align

import "testing"

// Frames at content 0 and 10 are at 0 and 2 in the recording, and the
// frame at content 9 is really at 1. Estimating 9 from content distance
// errs by 8; clamped, it errs by at most 2.
func TestBracketClamp(t *testing.T) {
	est, lo, hi := bracket(Placed{Content: 0, Pos: 0}, Placed{Content: 10, Pos: 2}, 9)
	if est != 2 || lo != 0 || hi != 2 {
		t.Errorf("bracket = %d in [%d, %d], want 2 in [0, 2]", est, lo, hi)
	}
	if est, _, _ := bracket(Placed{Content: 100, Pos: 500}, Placed{Content: 400, Pos: 900}, 160); est != 560 {
		t.Errorf("estimate within the bracket = %d, want 560", est)
	}
}
