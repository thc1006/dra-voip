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
	"fmt"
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

// cfgtestName is per process, so that test runs on one host do not meet.
var cfgtestName = fmt.Sprintf("%sg0a-cfgtest-%d", containers.Prefix, os.Getpid())

func TestCfgtestName(t *testing.T) {
	if want := fmt.Sprintf("-%d", os.Getpid()); !strings.HasSuffix(cfgtestName, want) {
		t.Errorf("container name %q does not end in %q", cfgtestName, want)
	}
}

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
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("g0.cfg", kamailio.G0)
	check := func() (string, error) {
		out, err := rt.RunOnce(t.Context(), containers.Spec{
			Name:    cfgtestName,
			Image:   kamailiocfg.Image,
			Labels:  map[string]string{"io.dravoip.tool": "g0run-test"},
			Mounts:  []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}},
			Workdir: "/cfg",
			Args:    []string{"-c", "-f", "/cfg/g0.cfg"},
		})
		return string(out), err
	}

	// Every variant a G0 call runs.
	for name, v := range map[string]kamailiocfg.Variant{
		"M01":         {},
		"same relay":  {SameRelay: true},
		"echo":        {OfferFlags: []string{kamailiocfg.EchoBackwards}},
		"transcoding": {OfferFlags: []string{kamailiocfg.ForceTranscoding}},
		"no relay":    {NoRelay: true},
		"answer only": {AnswerOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			var sets, variant bytes.Buffer
			if err := kamailiocfg.WriteSets(&sets, v.Topology(topology.G0a())); err != nil {
				t.Fatal(err)
			}
			if err := kamailiocfg.WriteVariant(&variant, v); err != nil {
				t.Fatal(err)
			}
			write("g0-sets.cfg", sets.Bytes())
			write("g0-variant.cfg", variant.Bytes())
			out, err := check()
			if err != nil || !strings.Contains(out, "config file ok") {
				t.Errorf("kamailio -c: %v\n%s", err, out)
			}
		})
	}
	// g0-variant.cfg is included first, so it goes last.
	for _, file := range []string{"g0-sets.cfg", "g0-variant.cfg"} {
		t.Run("without "+file, func(t *testing.T) {
			if err := os.Remove(filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}
			out, err := check()
			if err == nil || !strings.Contains(out, file) {
				t.Errorf("kamailio -c without %s: %v\n%s", file, err, out)
			}
		})
	}
}
