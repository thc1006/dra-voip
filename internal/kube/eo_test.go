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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const base = "/apis/dra.voip/v1alpha1/"

// request is what the fake API server received.
type request struct {
	method, path, query string
	body                map[string]any
}

// server answers every request with code and body and records the request.
func server(t *testing.T, code int, body any) (*rest.Config, *request) {
	t.Helper()
	got := &request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path, got.query = r.Method, r.URL.Path, r.URL.RawQuery
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &got.body); err != nil {
				t.Errorf("request body: %v", err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return &rest.Config{Host: srv.URL}, got
}

func eo(rv string) *v1alpha1.EndpointOwnership {
	return &v1alpha1.EndpointOwnership{
		TypeMeta:   metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "EndpointOwnership"},
		ObjectMeta: metav1.ObjectMeta{Name: "lab.10.77.0.11", ResourceVersion: rv},
	}
}

func newEO(t *testing.T, cfg *rest.Config) *EO {
	t.Helper()
	c, err := NewEO(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEOPaths(t *testing.T) {
	ctx := t.Context()
	for _, c := range []struct {
		name, method, path, query string
		call                      func(*EO) error
	}{
		{"get", "GET", base + "endpointownerships/lab.10.77.0.11", "", func(c *EO) error {
			_, err := c.Get(ctx, "lab.10.77.0.11")
			return err
		}},
		{"create", "POST", base + "endpointownerships", "", func(c *EO) error {
			_, err := c.Create(ctx, eo(""))
			return err
		}},
		{"update", "PUT", base + "endpointownerships/lab.10.77.0.11", "", func(c *EO) error {
			_, err := c.Update(ctx, eo("42"))
			return err
		}},
		{"update status", "PUT", base + "endpointownerships/lab.10.77.0.11/status", "", func(c *EO) error {
			_, err := c.UpdateStatus(ctx, eo("42"))
			return err
		}},
		{"list", "GET", base + "endpointownerships", "resourceVersion=7", func(c *EO) error {
			_, err := c.List(ctx, metav1.ListOptions{ResourceVersion: "7"})
			return err
		}},
		{"watch", "GET", base + "endpointownerships", "resourceVersion=7&watch=true", func(c *EO) error {
			w, err := c.Watch(ctx, metav1.ListOptions{ResourceVersion: "7"})
			if err == nil {
				w.Stop()
			}
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, got := server(t, http.StatusOK, eo("43"))
			if err := c.call(newEO(t, cfg)); err != nil {
				t.Fatal(err)
			}
			if got.method != c.method || got.path != c.path || got.query != c.query {
				t.Errorf("request %s %s?%s, want %s %s?%s", got.method, got.path, got.query, c.method, c.path, c.query)
			}
		})
	}
}

func TestEOSendsResourceVersion(t *testing.T) {
	for name, put := range map[string]func(*EO, *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error){
		"update": func(c *EO, o *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
			return c.Update(t.Context(), o)
		},
		"update status": func(c *EO, o *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
			return c.UpdateStatus(t.Context(), o)
		},
	} {
		cfg, got := server(t, http.StatusOK, eo("43"))
		out, err := put(newEO(t, cfg), eo("42"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		meta, _ := got.body["metadata"].(map[string]any)
		if meta["resourceVersion"] != "42" || got.body["kind"] != "EndpointOwnership" {
			t.Errorf("%s: body %v, want kind EndpointOwnership and resourceVersion 42", name, got.body)
		}
		if out.ResourceVersion != "43" {
			t.Errorf("%s: returned resourceVersion %q, want the server's 43", name, out.ResourceVersion)
		}
	}
}

func TestEOErrorsClassify(t *testing.T) {
	status := func(code int, reason metav1.StatusReason) metav1.Status {
		return metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status: metav1.StatusFailure, Code: int32(code), Reason: reason}
	}
	for _, c := range []struct {
		name                       string
		code                       int
		reason                     metav1.StatusReason
		notFound, exists, conflict bool
	}{
		{"not found", http.StatusNotFound, metav1.StatusReasonNotFound, true, false, false},
		{"already exists", http.StatusConflict, metav1.StatusReasonAlreadyExists, false, true, false},
		{"conflict", http.StatusConflict, metav1.StatusReasonConflict, false, false, true},
	} {
		cfg, _ := server(t, c.code, status(c.code, c.reason))
		_, err := newEO(t, cfg).Create(t.Context(), eo(""))
		if apierrors.IsNotFound(err) != c.notFound || apierrors.IsAlreadyExists(err) != c.exists || apierrors.IsConflict(err) != c.conflict {
			t.Errorf("%s: error %v: IsNotFound %v, IsAlreadyExists %v, IsConflict %v", c.name, err,
				apierrors.IsNotFound(err), apierrors.IsAlreadyExists(err), apierrors.IsConflict(err))
		}
	}
}

// Every verb of every client returns the error the API server answers.
func TestVerbsReturnError(t *testing.T) {
	cfg, _ := server(t, http.StatusConflict, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status: metav1.StatusFailure, Code: http.StatusConflict, Reason: metav1.StatusReasonConflict})
	for _, newClient := range []any{NewEO, NewRelayEpochs, NewBlockQuarantines, NewHolderReleases, NewControlTerms, NewSetAuthorities,
		NewRelays, NewAddressPartitions, NewRelayDrains, NewEpochDrains} {
		out := reflect.ValueOf(newClient).Call([]reflect.Value{reflect.ValueOf(cfg)})
		if !out[1].IsNil() {
			t.Fatal(out[1])
		}
		for m, verb := range out[0].Methods() {
			args := []reflect.Value{reflect.ValueOf(t.Context())}
			for i := 1; i < verb.Type().NumIn(); i++ {
				arg := reflect.New(verb.Type().In(i)).Elem()
				switch arg.Kind() {
				case reflect.String:
					arg.SetString("x")
				case reflect.Pointer:
					arg.Set(reflect.New(arg.Type().Elem()))
					obj := arg.Interface().(metav1.Object)
					obj.SetName("x")
					obj.SetNamespace("x")
				}
				args = append(args, arg)
			}
			rets := verb.Call(args)
			if err, _ := rets[len(rets)-1].Interface().(error); !apierrors.IsConflict(err) {
				t.Errorf("%s %s: %v, want the API server's conflict", out[0].Type(), m.Name, err)
			}
		}
	}
}
