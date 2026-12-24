//go:build e2e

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

package kind

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstallArgs installs the chart on a cluster with no workers, with
// fake go, kubectl and helm, and reads helm's arguments: D01 and D04 need
// relay.startDeadlineSeconds=0, and Metrics needs both metrics ports.
func TestInstallArgs(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	writeFiles(t, map[string]string{
		filepath.Join(bin, "go"):                      "#!/bin/sh\n",
		filepath.Join(bin, "kubectl"):                 "#!/bin/sh\n",
		filepath.Join(root, "hack", "fetch-helm.sh"):  "#!/bin/sh\necho \"$(dirname \"$0\")\"\n",
		filepath.Join(root, "hack", "v4.3.3", "helm"): "#!/bin/sh\necho \"$@\" >\"$(dirname \"$0\")/args\"\n",
	})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c := &Cluster{Root: root, Dir: t.TempDir(), Images: []string{"node", "controller", "relay", "rtpengine"}}
	c.install(t, 1)
	b, err := os.ReadFile(filepath.Join(root, "hack", "v4.3.3", "args"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--set relay.startDeadlineSeconds=0", "--set node.metricsPort=29400", "--set controller.metricsPort=9400"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("helm %s, want %s", strings.TrimSpace(string(b)), want)
		}
	}
}

// TestMetrics scrapes a cluster whose fake kubectl lists a dra-voip-node
// and a voip-controller Pod and answers each proxy request with its path.
func TestMetrics(t *testing.T) {
	bin := t.TempDir()
	pods := `{"items":[{"metadata":{"name":"dra-voip-node-x","labels":{"app.kubernetes.io/name":"dra-voip-node"}},"spec":{"nodeName":"w1"}},` +
		`{"metadata":{"name":"voip-controller-y","labels":{"app.kubernetes.io/name":"voip-controller"}},"spec":{"nodeName":"w2"}}]}`
	// The arguments after --kubeconfig FILE.
	writeFiles(t, map[string]string{filepath.Join(bin, "kubectl"): "#!/bin/sh\nshift 2\n" +
		"if [ \"$2\" = --raw ]; then printf %s \"$3\"; else printf %s '" + pods + "'; fi\n"})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	got, err := (&Cluster{Root: t.TempDir(), Dir: t.TempDir()}).Metrics()
	want := map[string]string{
		"dra-voip-node-w1":   "/api/v1/namespaces/dra-voip-system/pods/dra-voip-node-x:29400/proxy/metrics",
		"voip-controller-w2": "/api/v1/namespaces/dra-voip-system/pods/voip-controller-y:9400/proxy/metrics",
	}
	if err != nil || len(got) != len(want) {
		t.Fatalf("Metrics() = %q, %v, want %q", got, err, want)
	}
	for k, v := range want {
		if string(got[k]) != v {
			t.Errorf("Metrics()[%s] = %q, want %q", k, got[k], v)
		}
	}
}
