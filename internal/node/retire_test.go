//go:build linux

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

package node

import (
	"errors"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/reconcile"
)

// retireSpec has the record list testBlock retired.
func (tn *testNode) retireSpec() {
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	tn.api.eo.Spec = testEO().Spec
	tn.api.eo.Spec.Blocks[0].Retired = true
	tn.api.put(tn.api.eo.Status)
}

// A Prepare after the record retires the block is refused by the base its
// grant reads (design L246, L698).
func TestPrepareRetiredInBase(t *testing.T) {
	tn := newTestNode(t)
	tn.retireSpec()
	if _, err := tn.prepare(t); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), "is retired") {
		t.Errorf("Prepare = %v, want the block retired", err)
	}
	if open := tn.intents(t); len(open) != 0 {
		t.Errorf("intents %+v, want none", open)
	}
	if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" {
		t.Errorf("block %s held by %q, want Available with no holder", b.State, b.ClaimUID)
	}
}
