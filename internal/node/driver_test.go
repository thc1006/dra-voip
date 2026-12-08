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
	"testing"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/reconcile"
)

func TestDriverWithoutRecord(t *testing.T) {
	var d Driver
	c := testClaim(testUID)
	res, err := d.PrepareResourceClaims(t.Context(), []*resourceapi.ResourceClaim{c})
	if err != nil || !errors.Is(res[c.UID].Err, reconcile.ErrRetry) {
		t.Errorf("Prepare = %+v, %v; want the claim retried", res, err)
	}
	un, err := d.UnprepareResourceClaims(t.Context(), []kubeletplugin.NamespacedObject{{UID: c.UID}})
	if err != nil || !errors.Is(un[c.UID], reconcile.ErrRetry) {
		t.Errorf("Unprepare = %v, %v; want the claim retried", un, err)
	}
	if err := d.WatchHealthStatus(t.Context(), nil); !errors.Is(err, kubeletplugin.ErrHealthNotSupported) {
		t.Errorf("WatchHealthStatus = %v, want %v", err, kubeletplugin.ErrHealthNotSupported)
	}
}

func TestDriverServesNode(t *testing.T) {
	tn := newTestNode(t)
	var d Driver
	d.node.Store(tn.Node)
	c := testClaim(testUID)
	res, err := d.PrepareResourceClaims(t.Context(), []*resourceapi.ResourceClaim{c})
	if err != nil || res[c.UID].Err != nil || res[c.UID].Devices[0].CDIDeviceIDs[0] != files.CDIID(testUID) {
		t.Fatalf("Prepare = %+v, %v; want the claim's CDI device", res, err)
	}
	got, err := tn.entries(t.Context())
	if err != nil || len(got) != 1 || got[0].Name != testBlock || got[0].State != "Prepared" || got[0].Block.MediaFirst != 20000 {
		t.Errorf("entries = %+v, %v; want %s Prepared", got, err, testBlock)
	}
	un, err := d.UnprepareResourceClaims(t.Context(), []kubeletplugin.NamespacedObject{{UID: c.UID}})
	if err != nil || un[c.UID] != nil || tn.block(t).ClaimUID != "" {
		t.Errorf("Unprepare = %v, %v, holder %q; want the claim released", un, err, tn.block(t).ClaimUID)
	}
}
