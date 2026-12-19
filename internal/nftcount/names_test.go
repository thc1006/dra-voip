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

package nftcount

import "testing"

// The demo's nft rules, dra-voip-node and the plan's node probe all use
// these names, so changing them changes what each of them reads.
func TestNames(t *testing.T) {
	if got, want := Table+" "+MediaCounter("ep-0123456789abcdef01234567")+" "+GateCounter("ep-0123456789abcdef01234567"),
		"dravoip media-ep-0123456789abcdef01234567 gate-ep-0123456789abcdef01234567"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
