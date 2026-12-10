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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// start/register-early makes the node register before it rebuilds the
// files of a held claim, the order D11-G1 must catch.
func TestRunRegisterEarly(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(tn.CDI, files.CDIFileName(testUID))); err != nil {
		t.Fatal(err)
	}
	old := fault.Dir
	fault.Dir = t.TempDir()
	defer func() { fault.Dir = old }()
	err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+fault.StartRegisterEarly+`","action":"reorder","count":1}]`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	tn.log.Reset()
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	log := tn.log.String()
	register, rename := strings.Index(log, `"kind":"register"`), strings.Index(log, `"kind":"rename"`)
	if register < 0 || rename < 0 || register > rename {
		t.Errorf("events %q: want register, then the rebuild's rename", log)
	}
	if b, _ := os.ReadFile(filepath.Join(fault.Dir, "fault-hits.log")); !strings.Contains(string(b), fault.StartRegisterEarly) {
		t.Errorf("fault-hits.log %q does not name %s", b, fault.StartRegisterEarly)
	}
}
