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

package v1alpha1

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

// The SHA-256 of node, block and epoch of relayEpoch(), separated by 0x00,
// from printf '%s\0%s\0%s' worker-a ep-0cb72c033ccec166614dd336 $epoch | sha256sum.
const labEpochHash = "5b81b01f689c70a0a23bc048ed019d463bdcefde6fc2fd936ab74f123ac50ab7"

func TestRelayEpochName(t *testing.T) {
	s := relayEpoch().Spec
	if got, want := RelayEpochName(s.Node, s.Block, s.Epoch, false), "re-"+labEpochHash[:40]; got != want {
		t.Errorf("short name %s, want %s", got, want)
	}
	if got, want := RelayEpochName(s.Node, s.Block, s.Epoch, true), "re-"+labEpochHash; got != want {
		t.Errorf("long name %s, want %s", got, want)
	}
	// The longest node name: 253 characters in four labels.
	node := strings.Repeat("n", 63) + "." + strings.Repeat("o", 63) + "." + strings.Repeat("d", 63) + "." + strings.Repeat("e", 61)
	if len(node) != 253 || len(validation.IsDNS1123Subdomain(node)) > 0 {
		t.Fatalf("node %q is not a valid name of 253 characters", node)
	}
	for long, n := range map[bool]int{false: 43, true: 67} {
		name := RelayEpochName(node, s.Block, s.Epoch, long)
		if len(name) != n || len(validation.IsDNS1123Subdomain(name)) > 0 {
			t.Errorf("long %v: name %q of %d characters, want a valid name of %d", long, name, len(name), n)
		}
	}
	if RelayEpochName("ab", "c", s.Epoch, false) == RelayEpochName("a", "bc", s.Epoch, false) {
		t.Error("moving a byte between node and block keeps the name")
	}
}

func TestSetAuthorityName(t *testing.T) {
	if got, want := SetAuthorityName(7), "set-7"; got != want {
		t.Errorf("SetAuthorityName(7) = %s, want %s", got, want)
	}
}
