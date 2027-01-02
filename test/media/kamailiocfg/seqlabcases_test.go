//go:build g0a && linux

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

package kamailiocfg_test

import "testing"

// TestLabSequences runs the sequences of #2948 that the test leads on the
// lab, with the chart's own executor in its dravoip_faults build.
func TestLabSequences(t *testing.T) {
	s := newSeqLab(t)
	s.applied(s.authority().Spec)
	// A run starts from what the one before leaves.
	s.run(map[int]seqBody{})
}
