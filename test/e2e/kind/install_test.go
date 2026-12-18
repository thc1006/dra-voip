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

// TestInstallStartDeadline installs the chart on a cluster with no workers,
// with fake go, kubectl and helm, and reads helm's arguments: D01 and D04
// need relay.startDeadlineSeconds=0.
func TestInstallStartDeadline(t *testing.T) {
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
	if !strings.Contains(string(b), "--set relay.startDeadlineSeconds=0") {
		t.Errorf("helm %s, want --set relay.startDeadlineSeconds=0", strings.TrimSpace(string(b)))
	}
}
