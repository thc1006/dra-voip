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
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestDrainPaths(t *testing.T) {
	rd := &v1alpha1.RelayDrain{ObjectMeta: metav1.ObjectMeta{Name: "rd-1", ResourceVersion: "42"}}
	re := &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1", ResourceVersion: "42"}}
	drain := v1alpha1.Drain{Requested: true, Deadline: "2026-12-14T20:00:00Z"}
	for _, c := range []struct {
		name, method, path, kind string
		call                     func(cfg *rest.Config) error
		body                     map[string]any
	}{
		{"list", "GET", base + "relaydrains", "RelayDrainList", func(cfg *rest.Config) error {
			c, _ := NewRelayDrains(cfg)
			_, err := c.List(t.Context(), metav1.ListOptions{})
			return err
		}, nil},
		{"create", "POST", base + "relaydrains", "RelayDrain", func(cfg *rest.Config) error {
			c, _ := NewRelayDrains(cfg)
			_, err := c.Create(t.Context(), rd)
			return err
		}, nil},
		{"get", "GET", base + "relaydrains/rd-1", "RelayDrain", func(cfg *rest.Config) error {
			c, _ := NewRelayDrains(cfg)
			_, err := c.Get(t.Context(), "rd-1")
			return err
		}, nil},
		{"update", "PUT", base + "relaydrains/rd-1", "RelayDrain", func(cfg *rest.Config) error {
			c, _ := NewRelayDrains(cfg)
			_, err := c.Update(t.Context(), rd)
			return err
		}, nil},
		{"status", "PUT", base + "relaydrains/rd-1/status", "RelayDrain", func(cfg *rest.Config) error {
			c, _ := NewRelayDrains(cfg)
			_, err := c.UpdateStatus(t.Context(), rd)
			return err
		}, nil},
		{"drain", "PATCH", base + "relayepochs/re-1", "RelayEpoch", func(cfg *rest.Config) error {
			c, _ := NewEpochDrains(cfg)
			_, err := c.Patch(t.Context(), re, drain)
			return err
		}, map[string]any{"metadata": map[string]any{"resourceVersion": "42"}, "spec": map[string]any{"drain": map[string]any{"requested": true, "deadline": "2026-12-14T20:00:00Z"}}}},
	} {
		cfg, got := server(t, http.StatusOK, map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": c.kind})
		if err := c.call(cfg); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got.method != c.method || got.path != c.path {
			t.Errorf("%s: request %s %s, want %s %s", c.name, got.method, got.path, c.method, c.path)
		}
		if c.body != nil && !reflect.DeepEqual(got.body, c.body) {
			t.Errorf("%s: body %v, want %v", c.name, got.body, c.body)
		}
		if meta, _ := got.body["metadata"].(map[string]any); (c.name == "status" || c.name == "update") && meta["resourceVersion"] != "42" {
			t.Errorf("%s: body %v, want resourceVersion 42", c.name, got.body)
		}
	}
	// A merge patch leaves the rest of the spec as it is.
	var ctype string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctype = r.Header.Get("Content-Type")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"dra.voip/v1alpha1","kind":"RelayEpoch"}`))
	}))
	defer srv.Close()
	c, _ := NewEpochDrains(&rest.Config{Host: srv.URL})
	if _, err := c.Patch(t.Context(), re, drain); err != nil || ctype != "application/merge-patch+json" {
		t.Errorf("drain: %v, Content-Type %q; want a merge patch", err, ctype)
	}
	// Neither user deletes a RelayDrain, and voip-controller writes of a
	// RelayEpoch only spec.drain.
	if got, want := methods[*RelayDrains](), []string{"Create", "Get", "List", "Update", "UpdateStatus"}; !slices.Equal(got, want) {
		t.Errorf("RelayDrains methods %v, want %v", got, want)
	}
	if got, want := methods[*EpochDrains](), []string{"Patch"}; !slices.Equal(got, want) {
		t.Errorf("EpochDrains methods %v, want %v", got, want)
	}
}
