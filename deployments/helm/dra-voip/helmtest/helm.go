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

// Package helmtest finds the pinned Helm releases for the chart's tests,
// and lists what the administrator's roles are for.
package helmtest

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The Helm releases of hack/fetch-helm.sh. The tests render with Version;
// the chart's tests compare it with Version3.
const (
	Version  = "v4.3.3"
	Version3 = "v3.22.2"
)

var checked sync.Map // binaries whose version Bin has checked

// Bin returns the helm of version from DRAVOIP_HELM, or else from dir, the
// test's path to _output/helm, never the one on PATH, and fails if it
// reports another version. Without it the test skips, or fails when CI is
// true.
func Bin(t testing.TB, dir, version string) string {
	t.Helper()
	dir = cmp.Or(os.Getenv("DRAVOIP_HELM"), dir)
	bin := filepath.Join(dir, version, "helm")
	if _, err := os.Stat(bin); err != nil {
		msg := fmt.Sprintf("no helm %s in %s: run hack/fetch-helm.sh [DIR] and set DRAVOIP_HELM=DIR", version, dir)
		if os.Getenv("CI") == "true" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	if _, ok := checked.Load(bin); !ok {
		out, err := exec.Command(bin, "version", "--short").Output()
		if err != nil || !strings.HasPrefix(string(out), version+"+") {
			t.Fatalf("%s is not helm %s: %q, %v", bin, version, out, err)
		}
		checked.Store(bin, true)
	}
	return bin
}
