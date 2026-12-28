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
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	drapb "k8s.io/kubelet/pkg/apis/dra/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// taint is the dra.voip/state taint of the one published device.
func (r *testRun) taint(t *testing.T) string {
	t.Helper()
	d := r.devices(t, 1)[0]
	if len(d.Taints) == 0 {
		return "Available"
	}
	return d.Taints[0].Value
}

// waitTaint waits until the published device shows one of want.
func (r *testRun) waitTaint(t *testing.T, want ...string) string {
	t.Helper()
	for deadline := time.Now().Add(publishWait); ; time.Sleep(20 * time.Millisecond) {
		if got := r.taint(t); slices.Contains(want, got) || time.Now().After(deadline) {
			return got
		}
	}
}

// The kubelet's side of a relay Pod's life: the node publishes its block,
// a claim is prepared and unprepared over the plugin's gRPC socket, and
// the slice follows the block's state each round.
func TestRunPrepareUnprepareOverGRPC(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	if got := r.waitTaint(t, "Available"); got != "Available" {
		t.Fatalf("first publication: %s, want Available", got)
	}
	c := testClaim(testUID)
	c.Name = "relay-1-endpoint"
	if _, err := r.kube.ResourceV1().ResourceClaims(c.Namespace).Create(t.Context(), c, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient("unix://"+filepath.Join(r.pluginDir, "dra.sock"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	kubelet := drapb.NewDRAPluginClient(conn)
	claim := &drapb.Claim{Namespace: c.Namespace, Uid: testUID, Name: c.Name}
	prep, err := kubelet.NodePrepareResources(t.Context(), &drapb.NodePrepareResourcesRequest{Claims: []*drapb.Claim{claim}})
	if err != nil {
		t.Fatal(err)
	}
	res := prep.Claims[testUID]
	if res.Error != "" || len(res.Devices) != 1 || res.Devices[0].DeviceName != testBlock ||
		!slices.Equal(res.Devices[0].CdiDeviceIds, []string{files.CDIID(testUID)}) {
		t.Fatalf("NodePrepareResources = %+v; want %s with the claim's CDI device", res, testBlock)
	}
	if got := r.waitTaint(t, "Prepared"); got != "Prepared" {
		t.Errorf("after Prepare the device shows %s, want Prepared", got)
	}
	un, err := kubelet.NodeUnprepareResources(t.Context(), &drapb.NodeUnprepareResourcesRequest{Claims: []*drapb.Claim{claim}})
	if err != nil || un.Claims[testUID].Error != "" {
		t.Fatalf("NodeUnprepareResources = %+v, %v", un, err)
	}
	// A released block is cleaned and cooled before it is offered again.
	if got := r.waitTaint(t, "Cleaning", "Cooling"); got != "Cleaning" && got != "Cooling" {
		t.Errorf("after Unprepare the device shows %s, want Cleaning or Cooling", got)
	}
}

// Run ends only after a kubelet call in flight: a Prepare past its CAS
// still commits to state.db.
func TestRunEndsAfterPrepareInFlight(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	if got := r.waitTaint(t, "Available"); got != "Available" {
		t.Fatalf("first publication: %s, want Available", got)
	}
	c := testClaim(testUID)
	c.Name = "relay-1-endpoint"
	if _, err := r.kube.ResourceV1().ResourceClaims(c.Namespace).Create(t.Context(), c, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient("unix://"+filepath.Join(r.pluginDir, "dra.sock"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	stopped := make(chan error, 1)
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		go func() { stopped <- r.stop() }()
		select {
		case err := <-stopped:
			stopped <- err
			t.Error("Run ended with a Prepare in its CAS")
		case <-time.After(time.Second): // within the CAS's TAPI
		}
	}
	claim := &drapb.Claim{Namespace: c.Namespace, Uid: testUID, Name: c.Name}
	_, _ = drapb.NewDRAPluginClient(conn).NodePrepareResources(t.Context(), &drapb.NodePrepareResourcesRequest{Claims: []*drapb.Claim{claim}})
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	err = state.Update(db, func(tx *state.LocalTx) error {
		open, err := tx.Intents(testRecord)
		b, _, berr := tx.Block(testRecord, testBlock)
		if len(open) != 0 || b.State != "Prepared" {
			t.Errorf("after Run: intents %+v, block %s; want none and Prepared", open, b.State)
		}
		return errors.Join(err, berr)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Run ends only after a socket request in flight: an AuthorizeStart past
// its CAS still commits to state.db.
func TestRunEndsAfterAuthorizeInFlight(t *testing.T) {
	own := ownSocket(t) // open until the node has stopped
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", own)})
	stopped := make(chan error, 1)
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		go func() { stopped <- r.stop() }()
		select {
		case err := <-stopped:
			stopped <- err
			t.Error("Run ended with an AuthorizeStart in its CAS")
		case <-time.After(time.Second): // within the CAS's TAPI
		}
	}
	_, _ = tn.ask(testUID)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	err = state.Update(db, func(tx *state.LocalTx) error {
		open, err := tx.Intents(testRecord)
		b, _, berr := tx.Block(testRecord, testBlock)
		if len(open) != 0 || b.State != "Starting" {
			t.Errorf("after Run: intents %+v, block %s; want none and Starting", open, b.State)
		}
		return errors.Join(err, berr)
	})
	if err != nil {
		t.Fatal(err)
	}
}
