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

package g1

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// TestSharedEnd ends a watch-negative run in which a0 gets its Quarantined
// taint only while kubelet's journal is read, past the bound. Fake kubectl
// and podman serve the cluster.
func TestSharedEnd(t *testing.T) {
	bin := t.TempDir()
	late, content := sharedRun(t, quarantined())
	early := late
	early.Slices = []resourceapi.ResourceSlice{*late.Slices[0].DeepCopy()}
	early.Slices[0].Spec.Devices[0].Taints = nil
	_, before := sharedRun(t, early)
	relay := named(running("relay-1", "", ""), "voip-ns1", "worker")
	for name, c := range map[string]string{
		"kubectl": `#!/bin/sh
cd "${0%/*}"
case "$*" in
*" --watch "*" pods "*) cat pods && exec sleep 60 ;;
*" --watch "*) cat claims && exec sleep 60 ;;
*" logs "*) cat log ;;
*" -A "*) if [ -e tainted ]; then cat late; else cat early; fi ;;
*) cat node ;;
esac
`,
		"podman": `#!/bin/sh
cd "${0%/*}"
case "$*" in *journalctl*) touch tainted && cat journal ;; esac
`,
		"pods":    watchOf(t, []corev1.Pod{relay.Pod}),
		"claims":  content["watches/claims.json"],
		"log":     content["logs/dra-voip-node-worker.log"],
		"early":   before["snapshots/2-shared.json"],
		"late":    content["snapshots/2-shared.json"],
		"journal": journalLine(time.Now().Add(time.Hour), ""),
		"node":    `{"items":[{"metadata":{"labels":{"app.kubernetes.io/name":"dra-voip-node"}},"spec":{"nodeName":"worker"}}]}`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := &caseRun{t: t, c: &kind.Cluster{Root: bin, Dir: bin, Runtime: "podman", Workers: []string{"worker"}}, r: &VariantRun{}, dir: t.TempDir()}
	for _, path := range []string{"bindings-left.txt", "snapshots/1-running.json", "logs/dra-voip-node-before-second.log", "containers/relay-1-endpoint.json"} {
		k.save("x", "harness-log", path, []byte(content[path]))
	}
	pw, cw := k.watchRelays("voip-ns1")
	o := Quarantine(k.sharedEnd("worker", pw, cw))
	if o.Result != "fail" || !strings.Contains(string(o.Reasons[0]), "taint") {
		t.Errorf("got %s %q, want fail for the taint", o.Result, o.Reasons)
	}
	if _, err := os.Stat(filepath.Join(bin, "tainted")); err != nil {
		t.Errorf("the taint never came: %v", err)
	}
}
