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
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstallArgs makes a cluster with and without the pool, with fake
// commands, and reads the arguments of the first Helm that fetch-helm.sh
// pins: the chart's start deadline applies unless a case sets it, as D01 and
// D04 do, and Metrics needs both metrics ports.
func TestInstallArgs(t *testing.T) {
	for _, on := range []bool{false, true} {
		for _, values := range [][]string{nil, {"relay.startDeadlineSeconds=0"}} {
			t.Run(fmt.Sprintf("pool %v, values %q", on, values), func(t *testing.T) {
				p, _, hack := pool(t)
				bin, helm := t.TempDir(), filepath.Join(p.root, "hack", "v9.9.9", "helm")
				writeFiles(t, map[string]string{
					filepath.Join(bin, "go"):                       "#!/bin/sh\n",
					filepath.Join(bin, "kubectl"):                  "#!/bin/sh\n",
					filepath.Join(bin, "podman"):                   "#!/bin/sh\necho id\n",
					filepath.Join(hack, "nft.sh"):                  "#!/bin/sh\n",
					filepath.Join(p.root, "hack", "fetch-helm.sh"): "#!/bin/bash\nversions=(v9.9.9 v1.1.1)\n[[ $0 == bash ]] || dirname \"$0\"\n",
					helm: "#!/bin/sh\necho \"$@\" >\"$(dirname \"$0\")/args\"\n",
				})
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("CONTAINER_RUNTIME", "podman")
				p.on, p.runtime = on, "podman"
				t.Cleanup(func() {
					if err := p.close(context.WithoutCancel(t.Context())); err != nil {
						t.Error(err)
					}
				})
				var recs []ImageRecord
				for _, n := range []string{"node", "controller", "relay", "rtpengine"} {
					recs = append(recs, ImageRecord{Image: n, ImageID: "id"})
				}
				p.Cluster(t, filepath.Join(t.TempDir(), "cluster"), recs, 1, values...)
				b, err := os.ReadFile(filepath.Join(filepath.Dir(helm), "args"))
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(string(b), "--set relay.startDeadlineSeconds=0"); got != (values != nil) {
					t.Errorf("helm %s, want --set relay.startDeadlineSeconds=0 %v", strings.TrimSpace(string(b)), values != nil)
				}
				for _, want := range []string{"--set node.metricsPort=29400", "--set controller.metricsPort=9400"} {
					if !strings.Contains(string(b), want) {
						t.Errorf("helm %s, want %s", strings.TrimSpace(string(b)), want)
					}
				}
			})
		}
	}
}

// TestMetrics scrapes a cluster whose fake kubectl lists two dra-voip-node
// Pods and a voip-controller Pod and answers each proxy request with its
// path. For the second dra-voip-node it breaks off and exits 1, so Metrics
// must leave out what it wrote, as it does a third one's that is being
// deleted. The fake container runtime answers with its arguments.
func TestMetrics(t *testing.T) {
	bin := t.TempDir()
	pods := `{"items":[{"metadata":{"name":"dra-voip-node-x","labels":{"app.kubernetes.io/name":"dra-voip-node"}},"spec":{"nodeName":"w1"}},` +
		`{"metadata":{"name":"dra-voip-node-cut","labels":{"app.kubernetes.io/name":"dra-voip-node"}},"spec":{"nodeName":"w3"}},` +
		`{"metadata":{"name":"dra-voip-node-old","deletionTimestamp":"2026-12-19T10:00:00Z","labels":{"app.kubernetes.io/name":"dra-voip-node"}},"spec":{"nodeName":"w3"}},` +
		`{"metadata":{"name":"voip-controller-y","labels":{"app.kubernetes.io/name":"voip-controller"}},"spec":{"nodeName":"w2"},"status":{"podIP":"10.244.2.3"}}]}`
	// The arguments after --kubeconfig FILE.
	writeFiles(t, map[string]string{filepath.Join(bin, "kubectl"): "#!/bin/sh\nshift 2\n" +
		"if [ \"$2\" = --raw ]; then printf %s \"$3\"; else printf %s '" + pods + "'; fi\n" +
		"case $3 in *node-cut*) exit 1 ;; esac\n",
		filepath.Join(bin, "podman"): "#!/bin/sh\nprintf %s \"$*\"\n"})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	got, err := (&Cluster{Root: t.TempDir(), Dir: t.TempDir(), Runtime: "podman"}).Metrics()
	want := map[string]string{
		"dra-voip-node-w1":   "/api/v1/namespaces/dra-voip-system/pods/dra-voip-node-x:29400/proxy/metrics",
		"voip-controller-w2": "exec w2 curl -fsS --max-time 20 http://10.244.2.3:9400/metrics",
	}
	if err == nil || !strings.Contains(err.Error(), "metrics of dra-voip-node-cut") || len(got) != len(want) {
		t.Fatalf("Metrics() = %q, %v, want %q and an error for dra-voip-node-cut", got, err, want)
	}
	for k, v := range want {
		if string(got[k]) != v {
			t.Errorf("Metrics()[%s] = %q, want %q", k, got[k], v)
		}
	}
}
