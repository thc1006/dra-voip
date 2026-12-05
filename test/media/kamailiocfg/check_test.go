//go:build g0a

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
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestKamailioCheck parses g0.cfg with kamailio -c in the pinned image. That
// resolves module function names and modparams but runs no fixups.
func TestKamailioCheck(t *testing.T) {
	// The g0a tag asks for containers, so a missing podman is a failure.
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var sets bytes.Buffer
	if err := kamailiocfg.WriteSets(&sets, topology.G0a()); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"g0.cfg": kamailio.G0, "g0-sets.cfg": sets.Bytes()} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func() (string, error) {
		out, err := rt.RunOnce(t.Context(), containers.Spec{
			Name:    "dravoip-g0a-cfgtest",
			Image:   kamailiocfg.Image,
			Labels:  map[string]string{"io.dravoip.tool": "g0run-test"},
			Mounts:  []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}},
			Workdir: "/cfg",
			Args:    []string{"-c", "-f", "/cfg/g0.cfg"},
		})
		return string(out), err
	}

	t.Run("with sets", func(t *testing.T) {
		out, err := check()
		if err != nil || !strings.Contains(out, "config file ok") {
			t.Errorf("kamailio -c: %v\n%s", err, out)
		}
	})
	t.Run("without sets", func(t *testing.T) {
		if err := os.Remove(filepath.Join(dir, "g0-sets.cfg")); err != nil {
			t.Fatal(err)
		}
		out, err := check()
		if err == nil || !strings.Contains(out, "g0-sets.cfg") {
			t.Errorf("kamailio -c without g0-sets.cfg: %v\n%s", err, out)
		}
	})
}
