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

func TestRelayDrainName(t *testing.T) {
	for _, c := range []struct {
		target DrainTarget
		want   string
	}{
		// printf '%s\0%s\0%s' relay-a relay-1 0b7d5c4e-8a49-4c51-9f0d-3e2a1b6c7d8e | sha256sum
		{DrainTarget{Relay: RelayRef{Namespace: "relay-a", Name: "relay-1", UID: "0b7d5c4e-8a49-4c51-9f0d-3e2a1b6c7d8e"}}, "rd-c21666a3192350af5c1e26fbba7d34e9ef4c0595"},
		// printf '%s\0\0' worker-a | sha256sum
		{DrainTarget{Node: "worker-a"}, "rd-e97fee4532c5632d57c038429e6ab37d14b836d3"},
	} {
		if got := RelayDrainName(c.target); got != c.want {
			t.Errorf("RelayDrainName(%+v) = %s, want %s", c.target, got, c.want)
		}
	}
}
