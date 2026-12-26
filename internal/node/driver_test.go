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
	"fmt"
	"net/netip"
	"strings"
	"testing"

	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/publish/publishtest"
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
	var got []publish.Entry
	err = tn.Ledger.update(t.Context(), func(tx *ledgerTx) (err error) { got, _, _, err = tn.entries(tx, onAnyHost); return err })
	if err != nil || len(got) != 1 || got[0].Name != testBlock || got[0].State != "Prepared" || got[0].Block.MediaFirst != 20000 {
		t.Errorf("entries = %+v, %v; want %s Prepared", got, err, testBlock)
	}
	un, err := d.UnprepareResourceClaims(t.Context(), []kubeletplugin.NamespacedObject{{UID: c.UID}})
	if err != nil || un[c.UID] != nil || tn.block(t).ClaimUID != "" {
		t.Errorf("Unprepare = %v, %v, holder %q; want the claim released", un, err, tn.block(t).ClaimUID)
	}
}

func TestHandleErrorSendsPublishFailed(t *testing.T) {
	slice := schema.GroupResource{Group: "resource.k8s.io", Resource: "resourceslices"}
	for name, c := range map[string]struct {
		err  error
		want string // the Event's message, "" for none
	}{
		"denied": {fmt.Errorf("%w: %w", kubeletplugin.ErrRecoverable, apierrors.NewForbidden(slice, "worker-1-dra.voip-x", errors.New("denied by policy"))),
			"processing ResourceSlice objects, a transient error: "},
		"invalid": {fmt.Errorf("%w: %w", kubeletplugin.ErrRecoverable, apierrors.NewInvalid(schema.GroupKind{Group: "resource.k8s.io", Kind: "ResourceSlice"}, "x", field.ErrorList{field.Required(field.NewPath("spec"), "")})),
			"processing ResourceSlice objects, a configuration error: "},
		"dropped fields": {fmt.Errorf("%w: %w", kubeletplugin.ErrRecoverable, &resourceslice.DroppedFieldsError{PoolName: "worker-1"}),
			"processing ResourceSlice objects, a configuration error: "},
		"grpc": {errors.New("listener closed"), ""},
	} {
		client := publishtest.EventsClient()
		d := Driver{events: publish.NewNodeEvents(client.CoreV1(), "worker-1")}
		d.HandleError(t.Context(), c.err, "processing ResourceSlice objects")
		list, err := client.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, ev := range list.Items {
			if ev.Reason != "ResourceSlicePublishFailed" || ev.InvolvedObject.Name != "worker-1" {
				t.Errorf("%s: Event %+v, want ResourceSlicePublishFailed on worker-1", name, ev)
			}
			got = append(got, ev.Message)
		}
		switch {
		case c.want == "" && len(got) > 0:
			t.Errorf("%s: Events %q, want none", name, got)
		case c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.want)):
			t.Errorf("%s: Events %q, want one starting %q", name, got, c.want)
		}
	}
}

// onAnyHost takes every address for one of the host's.
func onAnyHost(netip.Addr) bool { return true }
