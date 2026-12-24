//go:build g0a && linux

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

package kamailiocfg_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

// kamailio -c takes -A HASH_TABLE_TOUT=N, as the chart's
// kamailio.hashTableTout passes it, and refuses a name in its place: only
// g2.cfg's modparam reads the value.
func TestG2HashTableTout(t *testing.T) {
	// The g0a tag asks for containers, so a missing podman is a failure.
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "g2.cfg"), kamailio.G2, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		define string
		ok     bool
	}{{"", true}, {"HASH_TABLE_TOUT=300", true}, {"HASH_TABLE_TOUT=x", false}} {
		args := []string{"-c", "-f", "/cfg/g2.cfg"}
		if tc.define != "" {
			args = append(args, "-A", tc.define)
		}
		out, err := rt.RunOnce(t.Context(), containers.Spec{
			// Unique, so that test runs on one host do not meet.
			Name:   fmt.Sprintf("%sg2cfg-check-%d-%d", containers.Prefix, os.Getpid(), time.Now().UnixNano()),
			Image:  kamailiocfg.Image,
			Labels: map[string]string{"io.dravoip.tool": "g2cfg-test"},
			Mounts: []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}},
			Args:   args,
		})
		if ok := err == nil && strings.Contains(string(out), "config file ok"); ok != tc.ok {
			t.Errorf("kamailio %s: %v, want ok %v\n%s", strings.Join(args, " "), err, tc.ok, out)
		}
	}
}
