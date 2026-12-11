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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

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
	t.Setenv("POD_NAMESPACE", "dra-voip-system")
	old := newClient
	t.Cleanup(func() { newClient = old })
	newClient = func(string) (controller.Client, kubernetes.Interface, error) {
		if c == nil {
			t.Error("connected to the cluster")
			return nil, nil, errors.New("no client")
		}
		// With the ledger, the relays send no Event.
		ledger := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays-ledger", Namespace: "voip-ns1"}}
		return c, fake.NewClientset(ledger), nil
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
		{[]string{"--witness-source=kamailio", "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e"}, "not implemented"},
		{[]string{"--witness-source=none", "extra"}, `unexpected argument "extra"`},
		{[]string{"--witness-source=none", "--bogus"}, "-bogus"},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1", "--relay-image=r"}, "needs --relay-image and --rtpengine-image"},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,", "--relay-image=r", "--rtpengine-image=e"}, `"voip-ns1," has an empty namespace`},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,voip-ns1", "--relay-image=r", "--rtpengine-image=e"}, "lists voip-ns1 twice"},
		{[]string{"--witness-source=none", "--managed-namespaces=Voip_ns1", "--relay-image=r", "--rtpengine-image=e"}, `"Voip_ns1" is not a namespace name`},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,dra-voip-system", "--relay-image=r", "--rtpengine-image=e"}, `own namespace "dra-voip-system"`},
	} {
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, rc, stderr.String())
		}
	}
}

func TestMainRunsWitnesses(t *testing.T) {
	relays := []string{"--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-demo-media"}
	for _, tc := range []struct {
		args   []string
		want   string
		events int
	}{
		{[]string{"--witness-source=none"}, "watch of EndpointOwnerships ended", 1},
		// RelayDemoMedia and WitnessSourceNone.
		{append([]string{"--witness-source=none"}, relays...), "watch of EndpointOwnerships ended", 2},
	} {
		c := &fakeClient{}
		connect(t, c)
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != 1 || !strings.Contains(stderr.String(), tc.want) || len(c.events) != tc.events {
			t.Errorf("%q: exit %d, events %q, stderr %q", tc.args, rc, c.events, stderr.String())
		}
	}
}

// signalClient's watch interrupts the process. With err, it then fails
// once the interrupt has ended its context; without, it stays open.
type signalClient struct {
	fakeClient
	err error
}

func (s *signalClient) Watch(ctx context.Context) (<-chan controller.Ownership, error) {
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		return nil, err
	}
	if s.err != nil {
		<-ctx.Done()
		return nil, s.err
	}
	return make(chan controller.Ownership), nil
}

// A signal ends the controller with 0, unless an error of its own
// comes with it.
func TestMainStopsOnSignal(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{nil, 0},
		{context.Canceled, 0},
		{errors.New("watch failed"), 1},
	} {
		connect(t, &signalClient{err: c.err})
		var stderr bytes.Buffer
		rc := run([]string{"--witness-source", "none"}, &stderr)
		if rc != c.want || (c.want == 0) == strings.Contains(stderr.String(), "voip-controller:") {
			t.Errorf("watch error %v: exit %d, stderr %q; want %d", c.err, rc, stderr.String(), c.want)
		}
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
