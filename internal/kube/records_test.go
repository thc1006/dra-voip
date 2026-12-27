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

package kube

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func methods[T any]() []string {
	var names []string
	for m := range reflect.TypeFor[T]().Methods() {
		names = append(names, m.Name)
	}
	slices.Sort(names)
	return names
}

func TestRelayEpochAndQuarantinePaths(t *testing.T) {
	ctx := t.Context()
	re := &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1", ResourceVersion: "42"}}
	bq := &v1alpha1.BlockQuarantine{ObjectMeta: metav1.ObjectMeta{Name: "bq-1"}}
	relay := func(cfg *rest.Config) *RelayEpochs {
		c, err := NewRelayEpochs(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	quarantine := func(cfg *rest.Config) *BlockQuarantines {
		c, err := NewBlockQuarantines(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, c := range []struct {
		name, method, path string
		call               func(*rest.Config) error
	}{
		{"relay create", "POST", base + "relayepochs", func(cfg *rest.Config) error { _, err := relay(cfg).Create(ctx, re); return err }},
		{"relay get", "GET", base + "relayepochs/re-1", func(cfg *rest.Config) error { _, err := relay(cfg).Get(ctx, "re-1"); return err }},
		{"relay list", "GET", base + "relayepochs", func(cfg *rest.Config) error {
			_, err := relay(cfg).List(ctx, metav1.ListOptions{})
			return err
		}},
		{"relay watch", "GET", base + "relayepochs", func(cfg *rest.Config) error {
			w, err := relay(cfg).Watch(ctx, metav1.ListOptions{})
			if err == nil {
				w.Stop()
			}
			return err
		}},
		{"relay delete", "DELETE", base + "relayepochs/re-1", func(cfg *rest.Config) error {
			return relay(cfg).Delete(ctx, "re-1", metav1.DeleteOptions{})
		}},
		{"relay status", "PUT", base + "relayepochs/re-1/status", func(cfg *rest.Config) error {
			_, err := relay(cfg).UpdateStatus(ctx, re)
			return err
		}},
		{"quarantine create", "POST", base + "blockquarantines", func(cfg *rest.Config) error {
			_, err := quarantine(cfg).Create(ctx, bq)
			return err
		}},
		{"quarantine get", "GET", base + "blockquarantines/bq-1", func(cfg *rest.Config) error {
			_, err := quarantine(cfg).Get(ctx, "bq-1")
			return err
		}},
		{"quarantine list", "GET", base + "blockquarantines", func(cfg *rest.Config) error {
			_, err := quarantine(cfg).List(ctx, metav1.ListOptions{})
			return err
		}},
	} {
		kind := "RelayEpoch"
		if strings.HasPrefix(c.name, "quarantine") {
			kind = "BlockQuarantine"
		}
		if strings.HasSuffix(c.name, "list") {
			kind += "List"
		}
		cfg, got := server(t, http.StatusOK, map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": kind})
		if err := c.call(cfg); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got.method != c.method || got.path != c.path {
			t.Errorf("%s: request %s %s, want %s %s", c.name, got.method, got.path, c.method, c.path)
		}
		if watch := got.query == "watch=true"; watch != (c.name == "relay watch") {
			t.Errorf("%s: query %q", c.name, got.query)
		}
		if c.name == "relay status" {
			if meta, _ := got.body["metadata"].(map[string]any); meta["resourceVersion"] != "42" {
				t.Errorf("relay status: body %v, want resourceVersion 42", got.body)
			}
		}
	}
	// The node may only use these verbs on the two kinds.
	if got, want := methods[*RelayEpochs](), []string{"Create", "Delete", "Get", "List", "UpdateStatus", "Watch"}; !slices.Equal(got, want) {
		t.Errorf("RelayEpochs methods %v, want %v", got, want)
	}
	if got, want := methods[*BlockQuarantines](), []string{"Create", "Get", "List"}; !slices.Equal(got, want) {
		t.Errorf("BlockQuarantines methods %v, want %v", got, want)
	}
}

func TestHolderReleasePaths(t *testing.T) {
	answer := map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "HolderRelease", "spec": map[string]any{"node": "worker-a"}}
	for _, c := range []struct {
		name, method, path string
		call               func(*HolderReleases) (*v1alpha1.HolderRelease, error)
	}{
		{"create", "POST", base + "holderreleases", func(h *HolderReleases) (*v1alpha1.HolderRelease, error) {
			return h.Create(t.Context(), &v1alpha1.HolderRelease{ObjectMeta: metav1.ObjectMeta{Name: "hr-1"}})
		}},
		{"get", "GET", base + "holderreleases/hr-1", func(h *HolderReleases) (*v1alpha1.HolderRelease, error) {
			return h.Get(t.Context(), "hr-1")
		}},
		{"list", "GET", base + "holderreleases", func(h *HolderReleases) (*v1alpha1.HolderRelease, error) {
			l, err := h.List(t.Context(), metav1.ListOptions{})
			if err != nil || len(l.Items) != 1 {
				return nil, fmt.Errorf("list %+v: %w", l, err)
			}
			return &l.Items[0], nil
		}},
		{"status", "PUT", base + "holderreleases/hr-1/status", func(h *HolderReleases) (*v1alpha1.HolderRelease, error) {
			return h.UpdateStatus(t.Context(), &v1alpha1.HolderRelease{ObjectMeta: metav1.ObjectMeta{Name: "hr-1", ResourceVersion: "42"}})
		}},
	} {
		body := answer
		if c.name == "list" {
			body = map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "HolderReleaseList", "items": []any{answer}}
		}
		cfg, got := server(t, http.StatusOK, body)
		h, err := NewHolderReleases(cfg)
		if err != nil {
			t.Fatal(err)
		}
		hr, err := c.call(h)
		if err != nil || hr.Spec.Node != "worker-a" {
			t.Errorf("%s: %+v, %v; want the answer's spec", c.name, hr, err)
		}
		if got.method != c.method || got.path != c.path {
			t.Errorf("%s: request %s %s, want %s %s", c.name, got.method, got.path, c.method, c.path)
		}
		if meta, _ := got.body["metadata"].(map[string]any); c.name == "status" && meta["resourceVersion"] != "42" {
			t.Errorf("status: body %v, want resourceVersion 42", got.body)
		}
	}
	if got, want := methods[*HolderReleases](), []string{"Create", "Get", "List", "UpdateStatus"}; !slices.Equal(got, want) {
		t.Errorf("HolderReleases methods %v, want %v", got, want)
	}
}

func TestAddressPartitionPaths(t *testing.T) {
	ap := &v1alpha1.AddressPartition{ObjectMeta: metav1.ObjectMeta{Name: "lab.192.0.2.10", ResourceVersion: "42"}}
	for _, c := range []struct {
		name, method, path string
		call               func(*AddressPartitions) (*v1alpha1.AddressPartition, error)
	}{
		{"create", "POST", base + "addresspartitions", func(a *AddressPartitions) (*v1alpha1.AddressPartition, error) {
			return a.Create(t.Context(), ap)
		}},
		{"get", "GET", base + "addresspartitions/lab.192.0.2.10", func(a *AddressPartitions) (*v1alpha1.AddressPartition, error) {
			return a.Get(t.Context(), ap.Name)
		}},
		{"update", "PUT", base + "addresspartitions/lab.192.0.2.10", func(a *AddressPartitions) (*v1alpha1.AddressPartition, error) {
			return a.Update(t.Context(), ap)
		}},
	} {
		cfg, got := server(t, http.StatusOK, map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "AddressPartition",
			"spec": map[string]any{"realm": "lab"}})
		a, err := NewAddressPartitions(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := c.call(a); err != nil || out.Spec.Realm != "lab" {
			t.Errorf("%s: %+v, %v; want the answer's spec", c.name, out, err)
		}
		// No resourceVersion in the query: the read is a consistent one.
		if got.method != c.method || got.path != c.path || got.query != "" {
			t.Errorf("%s: request %s %s?%s, want %s %s", c.name, got.method, got.path, got.query, c.method, c.path)
		}
		if meta, _ := got.body["metadata"].(map[string]any); c.name == "update" && meta["resourceVersion"] != "42" {
			t.Errorf("update: body %v, want resourceVersion 42", got.body)
		}
	}
}

func TestExecutorPaths(t *testing.T) {
	ct := &v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0", ResourceVersion: "42"}}
	sa := &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7", ResourceVersion: "42"}}
	for _, c := range []struct {
		name, method, path, kind string
		call                     func(*rest.Config) (int64, error)
	}{
		{"term get", "GET", base + "controlterms/kamailio-0", "ControlTerm", func(cfg *rest.Config) (int64, error) {
			c, _ := NewControlTerms(cfg)
			got, err := c.Get(t.Context(), "kamailio-0")
			return got.Spec.Term, err
		}},
		{"term update", "PUT", base + "controlterms/kamailio-0", "ControlTerm", func(cfg *rest.Config) (int64, error) {
			c, _ := NewControlTerms(cfg)
			got, err := c.Update(t.Context(), ct)
			return got.Spec.Term, err
		}},
		{"term status", "PUT", base + "controlterms/kamailio-0/status", "ControlTerm", func(cfg *rest.Config) (int64, error) {
			c, _ := NewControlTerms(cfg)
			got, err := c.UpdateStatus(t.Context(), ct)
			return got.Spec.Term, err
		}},
		{"set create", "POST", base + "setauthorities", "SetAuthority", func(cfg *rest.Config) (int64, error) {
			c, _ := NewSetAuthorities(cfg)
			got, err := c.Create(t.Context(), sa)
			return got.Spec.Term, err
		}},
		{"set get", "GET", base + "setauthorities/set-7", "SetAuthority", func(cfg *rest.Config) (int64, error) {
			c, _ := NewSetAuthorities(cfg)
			got, err := c.Get(t.Context(), "set-7")
			return got.Spec.Term, err
		}},
		{"set update", "PUT", base + "setauthorities/set-7", "SetAuthority", func(cfg *rest.Config) (int64, error) {
			c, _ := NewSetAuthorities(cfg)
			got, err := c.Update(t.Context(), sa)
			return got.Spec.Term, err
		}},
		{"set status", "PUT", base + "setauthorities/set-7/status", "SetAuthority", func(cfg *rest.Config) (int64, error) {
			c, _ := NewSetAuthorities(cfg)
			got, err := c.UpdateStatus(t.Context(), sa)
			return got.Spec.Term, err
		}},
		{"set list", "GET", base + "setauthorities", "SetAuthorityList", func(cfg *rest.Config) (int64, error) {
			c, _ := NewSetAuthorities(cfg)
			got, err := c.List(t.Context(), metav1.ListOptions{})
			if err != nil || len(got.Items) != 1 {
				return 0, err
			}
			return got.Items[0].Spec.Term, nil
		}},
	} {
		spec := map[string]any{"term": 3}
		cfg, got := server(t, http.StatusOK, map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": c.kind, "spec": spec,
			"items": []any{map[string]any{"spec": spec}}})
		if term, err := c.call(cfg); err != nil || term != 3 {
			t.Errorf("%s: term %d, %v; want the answer's 3", c.name, term, err)
		}
		// No resourceVersion: each read is a consistent one.
		if got.method != c.method || got.path != c.path || got.query != "" {
			t.Errorf("%s: request %s %s?%s, want %s %s", c.name, got.method, got.path, got.query, c.method, c.path)
		}
		if meta, _ := got.body["metadata"].(map[string]any); c.method == "PUT" && meta["resourceVersion"] != "42" {
			t.Errorf("%s: body %v, want resourceVersion 42", c.name, got.body)
		}
		// The policy lets an administrator create only the inventory's fields.
		if spec, _ := got.body["spec"].(map[string]any); c.method == "POST" && !slices.Equal(slices.Sorted(maps.Keys(spec)), []string{"member", "revision", "setID"}) {
			t.Errorf("%s: spec %v, want only setID, member and revision", c.name, spec)
		}
	}
	// voip-controller writes the spec of either kind, dra-voip-plan creates
	// SetAuthorities, and the executor writes only the status.
	if got, want := methods[*ControlTerms](), []string{"Get", "Update", "UpdateStatus"}; !slices.Equal(got, want) {
		t.Errorf("ControlTerms methods %v, want %v", got, want)
	}
	want := []string{"Create", "Get", "List", "Update", "UpdateStatus"}
	if got := methods[*SetAuthorities](); !slices.Equal(got, want) {
		t.Errorf("SetAuthorities methods %v, want %v", got, want)
	}
}

func TestRelayPaths(t *testing.T) {
	rl := &v1alpha1.Relay{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", ResourceVersion: "42"}}
	ns := base + "namespaces/voip-ns1/"
	for _, c := range []struct {
		name, method, path, kind, query string
		call                            func(*Relays) error
	}{
		{"list", "GET", ns + "relays", "RelayList", "", func(r *Relays) error {
			_, err := r.List(t.Context(), "voip-ns1", metav1.ListOptions{})
			return err
		}},
		{"watch", "GET", ns + "relays", "Relay", "watch=true", func(r *Relays) error {
			w, err := r.Watch(t.Context(), "voip-ns1", metav1.ListOptions{})
			if err == nil {
				w.Stop()
			}
			return err
		}},
		{"status", "PUT", ns + "relays/relay-1/status", "Relay", "", func(r *Relays) error {
			_, err := r.UpdateStatus(t.Context(), rl)
			return err
		}},
	} {
		cfg, got := server(t, http.StatusOK, map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": c.kind})
		r, err := NewRelays(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.call(r); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got.method != c.method || got.path != c.path || got.query != c.query {
			t.Errorf("%s: request %s %s?%s, want %s %s?%s", c.name, got.method, got.path, got.query, c.method, c.path, c.query)
		}
		if meta, _ := got.body["metadata"].(map[string]any); c.method == "PUT" && meta["resourceVersion"] != "42" {
			t.Errorf("%s: body %v, want resourceVersion 42", c.name, got.body)
		}
	}
	// voip-controller never writes the spec of a Relay.
	if got, want := methods[*Relays](), []string{"List", "UpdateStatus", "Watch"}; !slices.Equal(got, want) {
		t.Errorf("Relays methods %v, want %v", got, want)
	}
}
