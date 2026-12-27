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
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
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

// TestG2CheckDefines parses g2.cfg with kamailio -c for every combination
// of its defines. One idle Kamailio runs them all: a container start each
// took 6 s on a loaded host.
func TestG2CheckDefines(t *testing.T) {
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "g2.cfg"), kamailio.G2, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "idle.cfg"), []byte(idleCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	var defines []string
	for _, m := range regexp.MustCompile(`(?m)^#!ifn?def (\w+)$`).FindAllStringSubmatch(string(kamailio.G2), -1) {
		if !slices.Contains(defines, m[1]) {
			defines = append(defines, m[1])
		}
	}
	if len(defines) == 0 {
		t.Fatal("g2.cfg has no defines")
	}
	// A define that g2.cfg uses as a value gets one from values.
	values := map[string]string{"HASH_TABLE_TOUT": "300", "CALL_LIMIT": "600"}
	for i, d := range defines {
		if v, ok := values[d]; ok {
			defines[i] += "=" + v
		} else if regexp.MustCompile(`(?m)^[^#\n]*\b` + d + `\b`).MatchString(string(kamailio.G2)) {
			t.Fatalf("g2.cfg uses define %s as a value: add it to values in TestG2CheckDefines", d)
		}
	}
	sets := make([][]string, 1<<len(defines))
	var script strings.Builder
	for set := range sets {
		for i, d := range defines {
			if set&(1<<i) != 0 {
				sets[set] = append(sets[set], d)
			}
		}
		fmt.Fprintf(&script, "echo %s; kamailio -c %s", defcheckMark, strings.Join(g2Args, " "))
		for _, d := range sets[set] {
			script.WriteString(" -A " + d)
		}
		script.WriteString(" 2>&1; echo rc=$?\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "check.sh"), []byte(script.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%sg2-defines-%d", containers.Prefix, os.Getpid())
	err = rt.Start(t.Context(), containers.Spec{Name: name, Image: kamailiocfg.Image,
		Labels: map[string]string{"io.dravoip.tool": "g0run-test"},
		Mounts: []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}}, Workdir: "/cfg",
		Args: []string{"-f", "/cfg/idle.cfg"}})
	t.Cleanup(func() { containertest.Remove(t, rt, name) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	out, err := rt.ExecOutput(ctx, name, "sh", "/cfg/check.sh")
	if err != nil {
		last := out[max(0, bytes.LastIndex(out, []byte(defcheckMark))):]
		t.Fatalf("%v with %d kamailio -c started; the last one's output:\n%s", err, bytes.Count(out, []byte(defcheckMark)), last)
	}
	runs := strings.Split(string(out), defcheckMark+"\n")[1:]
	if len(runs) != len(sets) {
		t.Fatalf("%d kamailio -c runs, want %d:\n%s", len(runs), len(sets), out)
	}
	for set, run := range runs {
		if !strings.Contains(run, "config file ok") || !strings.HasSuffix(run, "rc=0\n") {
			t.Errorf("kamailio -c with %q:\n%s", sets[set], run)
		}
	}
}

// defcheckMark starts the output of each kamailio -c of TestG2CheckDefines.
const defcheckMark = "== kamailio -c"

// idleCfg keeps a Kamailio running, with no network but its loopback.
const idleCfg = `#!KAMAILIO
log_stderror=yes
children=1
disable_tcp=yes
listen=udp:127.0.0.1:5060
request_route {
	exit;
}
`
