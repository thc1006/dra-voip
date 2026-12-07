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
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/plan"
)

// fakeCluster has one node, n1, whose node-facts prints facts.
func fakeCluster(t *testing.T, facts string) {
	t.Helper()
	oldKube, oldExec, oldSelf := newKube, nodeExec, self
	t.Cleanup(func() { newKube, nodeExec, self = oldKube, oldExec, oldSelf })
	newKube = func(string) (kubernetes.Interface, error) {
		return fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}), nil
	}
	self = func() ([]byte, error) { return []byte("probe"), nil }
	nodeExec = func(via string) (plan.Exec, error) {
		if _, err := plan.NodeExec(via); err != nil {
			return nil, err
		}
		return func(context.Context, string, io.Reader, ...string) ([]byte, error) { return []byte(facts), nil }, nil
	}
}

func TestMainPreflight(t *testing.T) {
	for _, tc := range []struct {
		facts, line string
		rc          int
	}{
		{`{"netnsMode":"ioctl"}`, "ok   state-dir n1\n", 0},
		{`{"netnsMode":"ioctl","stateDir":"/var/lib/dra-voip is on tmpfs"}`, "FAIL state-dir n1: /var/lib/dra-voip is on tmpfs\n", 1},
	} {
		fakeCluster(t, tc.facts)
		var stdout, stderr bytes.Buffer
		rc := Main([]string{"preflight", "-exec", "podman"}, &stdout, &stderr)
		if rc != tc.rc || !strings.HasPrefix(stdout.String(), tc.line) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tc.facts, rc, stdout.String(), stderr.String())
		}
		if failed := strings.Contains(stderr.String(), "must not be installed"); failed != (tc.rc == 1) {
			t.Errorf("%s: stderr %q", tc.facts, stderr.String())
		}
	}
	for _, args := range [][]string{{"preflight"}, {"preflight", "-exec", "docker"}} {
		var stdout, stderr bytes.Buffer
		if rc := Main(args, &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), "usage:") {
			t.Errorf("%q: exit %d, stderr %q", args, rc, stderr.String())
		}
	}
}

func TestMainNodeFacts(t *testing.T) {
	var stdout, stderr bytes.Buffer
	rc := Main([]string{"node-facts"}, &stdout, &stderr)
	if runtime.GOOS != "linux" {
		if rc != 1 {
			t.Errorf("exit %d on %s", rc, runtime.GOOS)
		}
		return
	}
	var f plan.HostFacts
	if err := json.Unmarshal(stdout.Bytes(), &f); rc != 0 || err != nil || f.NetNSMode == "" {
		t.Errorf("exit %d, %v, stdout %q, stderr %q", rc, err, stdout.String(), stderr.String())
	}
}
