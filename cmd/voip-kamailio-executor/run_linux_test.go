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

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/controller"
)

// endedWatch's watch ends at once.
type endedWatch struct{}

func (endedWatch) Watch(context.Context) (<-chan controller.Ownership, error) {
	c := make(chan controller.Ownership)
	close(c)
	return c, nil
}

func (endedWatch) Answer(context.Context, string, string, controller.Witness) error { return nil }

func (endedWatch) Warn(context.Context, string, string) error { return nil }

// The executor takes its lock in --dir and runs until the watch ends.
func TestRunExecutor(t *testing.T) {
	old := newClient
	t.Cleanup(func() { newClient = old })
	var kubeconfig string
	newClient = func(k string) (*clients, error) {
		kubeconfig = k
		return &clients{watch: endedWatch{}}, nil
	}
	dir := t.TempDir()
	var stderr bytes.Buffer
	rc := run([]string{"--control-term=kamailio-0", "--ctl=" + filepath.Join(dir, "ctl"), "--database=postgres://kamailio@127.0.0.1/kamailio",
		"--dir=" + dir, "--kubeconfig=kc"}, &stderr)
	if rc != 1 || !strings.Contains(stderr.String(), "watch of EndpointOwnerships ended") || kubeconfig != "kc" {
		t.Errorf("exit %d, kubeconfig %q, stderr %q; want 1 once the watch ended", rc, kubeconfig, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "lock")); err != nil {
		t.Errorf("no lock in --dir: %v", err)
	}
}

// A reopen after a Kamailio restart reads and acknowledges every set; 40
// requests must not wait for client-go's default limit of 5 a second.
func TestNewClientBurst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"dra.voip/v1alpha1","kind":"SetAuthority","metadata":{"name":"set-1"}}`))
	}))
	t.Cleanup(srv.Close)
	cfg := filepath.Join(t.TempDir(), "kubeconfig")
	kc := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: '" + srv.URL + "'}}]\n" +
		"contexts: [{name: c, context: {cluster: c, user: u}}]\ncurrent-context: c\nusers: [{name: u, user: {}}]\n"
	if err := os.WriteFile(cfg, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POD_NAMESPACE", "kamailio")
	t.Setenv("POD_NAME", "kamailio-0")
	cl, err := newClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for range 40 {
		if _, err := cl.sets.Get(t.Context(), "set-1"); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("40 SetAuthority Gets took %v, want under 1s", d)
	}
}
