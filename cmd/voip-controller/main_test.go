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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/internal/controller"
)

// fakeClient's watch ends at once.
type fakeClient struct{ events []string }

func (f *fakeClient) Watch(context.Context) (<-chan controller.Ownership, error) {
	c := make(chan controller.Ownership)
	close(c)
	return c, nil
}

func (f *fakeClient) Answer(context.Context, string, string, controller.Witness) error { return nil }

func (f *fakeClient) Warn(_ context.Context, reason, _ string) error {
	f.events = append(f.events, reason)
	return nil
}

func connect(t *testing.T, c controller.Client) {
	old := newClient
	t.Cleanup(func() { newClient = old })
	newClient = func(string) (controller.Client, error) {
		if c == nil {
			t.Error("connected to the cluster")
			return nil, errors.New("no client")
		}
		return c, nil
	}
}

func TestMainWitnessSourceRequired(t *testing.T) {
	connect(t, nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--witness-source is required"},
		{[]string{"--witness-source", ""}, "--witness-source is required"},
		{[]string{"--witness-source", "bogus"}, `"bogus" is neither`},
		{[]string{"--witness-source=none", "extra"}, `unexpected argument "extra"`},
		{[]string{"--witness-source=none", "--bogus"}, "-bogus"},
	} {
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, rc, stderr.String())
		}
	}
}

func TestMainRunsWitnesses(t *testing.T) {
	for _, tc := range []struct {
		source, want string
		events       int
	}{
		{"none", "watch of EndpointOwnerships ended", 1},
		{"kamailio", "not implemented", 0},
	} {
		c := &fakeClient{}
		connect(t, c)
		var stderr bytes.Buffer
		if rc := run([]string{"--witness-source", tc.source}, &stderr); rc != 1 || !strings.Contains(stderr.String(), tc.want) || len(c.events) != tc.events {
			t.Errorf("%s: exit %d, events %q, stderr %q", tc.source, rc, c.events, stderr.String())
		}
	}
}

// signalClient's watch interrupts the process and then stays open.
type signalClient struct{ fakeClient }

func (s *signalClient) Watch(context.Context) (<-chan controller.Ownership, error) {
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		return nil, err
	}
	return make(chan controller.Ownership), nil
}

func TestMainStopsOnSignal(t *testing.T) {
	connect(t, &signalClient{})
	var stderr bytes.Buffer
	if rc := run([]string{"--witness-source", "none"}, &stderr); rc != 0 || strings.Contains(stderr.String(), "voip-controller:") {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
}

func TestMainNeedsOwnPod(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "kubeconfig")
	kc := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: 'https://127.0.0.1:1'}}]\n" +
		"contexts: [{name: c, context: {cluster: c, user: u}}]\ncurrent-context: c\nusers: [{name: u, user: {}}]\n"
	if err := os.WriteFile(cfg, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POD_NAME", "")
	t.Setenv("POD_NAMESPACE", "dra-voip-system")
	var stderr bytes.Buffer
	if rc := run([]string{"--witness-source=none", "--kubeconfig", cfg}, &stderr); rc != 1 || !strings.Contains(stderr.String(), "POD_NAMESPACE and POD_NAME") {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
}
