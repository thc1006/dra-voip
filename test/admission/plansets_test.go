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

package admission

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// dra-voip-plan, as an administrator, creates a block's set with only the
// inventory's fields, appends the block once the set is acknowledged, and
// disables the set once the node reports the block Retired.
func TestPlanSets(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	eo := endpointOwnership("worker-a")
	mustCreate(t, admin, eo)
	block := v1alpha1.BlockEntry{AdvertisedIP: "192.0.2.10", MediaFirst: 20000, MediaLast: 20255,
		GateIngress:  v1alpha1.ListenerSpec{Transport: "UDP", BindIP: "192.0.2.10", Port: 25001},
		RelayBackend: v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001}, KamailioSetID: 1, Authority: "dra"}
	b, _ := endpoint.ParseBlockEntry(v1alpha1.EndpointOwnershipSpec{Realm: "demo", LocalIP: "192.0.2.10"}, block)
	block.Name = endpoint.DeviceName(b)
	out := &plan.Output{Records: []plan.OutputRecord{{Name: "demo.192.0.2.10", NodeName: "worker-a", Realm: "demo",
		LocalIP: "192.0.2.10", IPFamily: "IPv4", Blocks: []v1alpha1.BlockEntry{block}}}}

	cfg := &rest.Config{Host: e.url, Transport: e.admin.Transport,
		Impersonate: rest.ImpersonationConfig{UserName: "kubernetes-admin", Groups: []string{adminGroup}}}
	eos, err := kube.NewEO(cfg)
	if err != nil {
		t.Fatal(err)
	}
	epochs, err := kube.NewRelayEpochs(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sets, err := kube.NewSetAuthorities(cfg)
	if err != nil {
		t.Fatal(err)
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := plan.NewClient(kc, eos, epochs)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	added := make(chan error, 1)
	go func() {
		_, err := plan.AddBlock(ctx, c, sets, out, "demo.192.0.2.10")
		added <- err
	}()
	path := objectPath(setAuthority("set-1"))
	for code := 0; code != http.StatusOK; code, _ = admin.Do(t, http.MethodGet, path, nil) {
		select {
		case err := <-added:
			t.Fatalf("AddBlock ended before it created the set: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	waitSet(t, admin, "set-1", v1alpha1.SetAuthoritySpec{SetID: 1, Member: "udp:192.0.2.10:25001", Revision: 1})
	var rec v1alpha1.EndpointOwnership
	fromObject(t, getObject(t, admin, objectPath(eo)), &rec)
	if len(rec.Spec.Blocks) != 0 {
		t.Errorf("blocks %+v before the set's acknowledgement, want none", rec.Spec.Blocks)
	}
	// No one but the Kamailio executor, not installed here, writes the status.
	var s v1alpha1.SetAuthority
	fromObject(t, getObject(t, admin, path), &s)
	s.Status = v1alpha1.SetAuthorityStatus{Revision: 1, Incarnation: "tok-1", ReadBack: "Matched", Time: "2026-12-14T00:00:00Z"}
	dropPolicy(t, e, "setauthorities.dra.voip", admin, http.MethodPut, path+"/status", &s)
	allowed(t, admin, http.MethodPut, path+"/status", &s)
	if err := <-added; err != nil {
		t.Fatalf("AddBlock: %v", err)
	}
	fromObject(t, getObject(t, admin, objectPath(eo)), &rec)
	if len(rec.Spec.Blocks) != 1 || rec.Spec.Blocks[0] != block {
		t.Fatalf("blocks %+v, want %+v", rec.Spec.Blocks, block)
	}

	if _, err := plan.Retire(ctx, c, "demo.192.0.2.10", block.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.DisableSet(ctx, c, sets, "demo.192.0.2.10", block.Name); !errors.Is(err, plan.ErrNotRetired) {
		t.Errorf("DisableSet before the node reports the block Retired: %v, want ErrNotRetired", err)
	}
	node := e.As(nodeUser, []string{"system:serviceaccounts"}, map[string][]string{"authentication.kubernetes.io/node-name": {"worker-a"}})
	obj := getObject(t, admin, objectPath(eo))
	obj["status"] = map[string]any{"generation": 1, "writerIncarnation": 1, "txnID": strings.Repeat("2", 32),
		"bootNonce": strings.Repeat("3", 32), "writeID": strings.Repeat("4", 32),
		"retiredBlocks": []any{map[string]any{"name": block.Name, "clean": true}}}
	allowed(t, node, http.MethodPut, objectPath(eo)+"/status", obj)
	disabled := make(chan error, 1)
	go func() {
		_, err := plan.DisableSet(ctx, c, sets, "demo.192.0.2.10", block.Name)
		disabled <- err
	}()
	waitSet(t, admin, "set-1", v1alpha1.SetAuthoritySpec{SetID: 1, Member: "udp:192.0.2.10:25001", Disabled: true, Revision: 2})
	fromObject(t, getObject(t, admin, path), &s)
	s.Status.Revision = 2
	allowed(t, admin, http.MethodPut, path+"/status", &s)
	if err := <-disabled; err != nil {
		t.Errorf("DisableSet: %v", err)
	}
}
