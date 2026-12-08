//go:build dravoip_faults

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
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// Each step of an Unprepare that fails keeps the holder, and the claim's
// revocation, until kubelet calls again (design L300).
func TestUnprepareFailureKeepsHolder(t *testing.T) {
	for _, point := range []string{fault.UnprepareAfterRevoke, fault.UnprepareAfterCDIDelete, fault.UnprepareAfterConfigDelete} {
		tn := newTestNode(t)
		tn.prepared(t)
		old := fault.Dir
		fault.Dir = t.TempDir()
		err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+point+`","action":"error","count":1,"errno":5}]`), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		err = tn.unprepare(t, testUID)
		fault.Dir = old
		if err == nil {
			t.Fatalf("%s: no error", point)
		}
		if b := tn.block(t); b.ClaimUID != testUID || !tn.revoked(t, testUID) {
			t.Errorf("%s: holder %q, revoked %v; want the holder kept and the revocation", point, b.ClaimUID, tn.revoked(t, testUID))
		}
		if err := tn.unprepare(t, testUID); err != nil || tn.block(t).ClaimUID != "" {
			t.Errorf("%s: retry %v, holder %q", point, err, tn.block(t).ClaimUID)
		}
	}
}

// The revocation abandons an open AuthorizeStart intent too (design
// L267): an Unprepare that stops after it, during the CAS, keeps the
// block from starting.
func TestUnprepareAbandonsAuthorizeIntent(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	old := fault.Dir
	fault.Dir = t.TempDir()
	defer func() { fault.Dir = old }()
	err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+fault.UnprepareAfterRevoke+`","action":"error","count":1,"errno":5}]`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		if err := tn.unprepare(t, testUID); err == nil {
			t.Error("Unprepare did not stop after the revocation")
		}
	}
	if r := tn.authorize(t); r.Result == authority.OK {
		t.Errorf("reply %+v, want a refusal", r)
	}
	if b := tn.block(t); b.State != "Prepared" || b.Epoch != (ids.EpochID{}) {
		t.Errorf("block %s with epoch %v, want Prepared with none", b.State, b.Epoch)
	}
}
