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
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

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

func TestEvent(t *testing.T) {
	kc := fake.NewClientset()
	pod := corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: "kamailio", Name: "kamailio-0"}
	if err := event(kc.CoreV1(), pod, corev1.EventTypeWarning)(t.Context(), "SetMembers", "no witness is written"); err != nil {
		t.Fatal(err)
	}
	l, err := kc.CoreV1().Events("kamailio").List(t.Context(), metav1.ListOptions{})
	if err != nil || len(l.Items) != 1 {
		t.Fatalf("events %+v, %v; want one", l, err)
	}
	ev := l.Items[0]
	if ev.InvolvedObject != pod || ev.Type != corev1.EventTypeWarning || ev.Reason != "SetMembers" || ev.Source.Component != "voip-kamailio-executor" {
		t.Errorf("event %+v; want a SetMembers Warning about the Pod from voip-kamailio-executor", ev)
	}
}
