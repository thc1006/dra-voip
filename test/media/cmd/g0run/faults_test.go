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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const media = `iifname \"lm-ua-2\" ip saddr 10.77.0.22 udp sport 4000-4001`

// writePlan writes a plan of the hold of ua-b's media and of more steps.
func writePlan(t *testing.T, more string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "plan.json")
	p := `{"steps": [{"id": "media-b", "kind": "port-block", "match": "` + media + `", "on": "20s", "off": "95s"}` + more + `]}`
	if err := os.WriteFile(name, []byte(p), 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

// trailing writes a plan followed by a second object.
func trailing(t *testing.T) string {
	t.Helper()
	name := writePlan(t, "")
	b, err := os.ReadFile(name)
	if err == nil {
		err = os.WriteFile(name, append(b, `{"steps": []}`...), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func records(t *testing.T, out string) []runjson.Injection {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "injections", "faults.json"))
	var ins []runjson.Injection
	if err == nil {
		err = json.Unmarshal(b, &ins)
	}
	if err != nil {
		t.Fatal(err)
	}
	return ins
}

func TestFaultsDryRun(t *testing.T) {
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"faults", "-dry-run", "-plan", writePlan(t, ""), "-out", out}, &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d: %s", rc, stderr.String())
	}
	if lines := strings.Split(strings.TrimSpace(stdout.String()), "\n"); len(lines) != 3 || !strings.HasPrefix(lines[0], "+20s inject media-b add rule bridge dravoip_lab pre ") ||
		!strings.HasPrefix(lines[2], "+1m35s inject media-b-off replace rule bridge dravoip_lab pre handle 1 ") {
		t.Errorf("dry run printed\n%s", stdout.String())
	}
	if ins := records(t, out); len(ins) != 2 || !ins[0].Observed || ins[1].Kind != "unblock" {
		t.Errorf("records %+v", ins)
	}

	// A step on a tap that is not the lab's is refused, and the run fails.
	elsewhere := `, {"id": "x", "kind": "port-block", "match": "iifname \"eth0\"", "on": "1s", "off": "2s"}`
	stderr.Reset()
	if rc := run([]string{"faults", "-dry-run", "-plan", writePlan(t, elsewhere), "-out", t.TempDir()}, io.Discard, &stderr); rc != 1 || !strings.Contains(stderr.String(), "x: not observed") {
		t.Errorf("exit %d, stderr %s; want 1 and x not observed", rc, stderr.String())
	}
}

func TestFaultsUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"no plan":       {"-dry-run", "-out", t.TempDir()},
		"no out":        {"-dry-run", "-plan", writePlan(t, "")},
		"no state":      {"-plan", writePlan(t, ""), "-out", t.TempDir()},
		"bad time":      {"-dry-run", "-plan", writePlan(t, `, {"id": "y", "on": "soon", "off": "2s"}`), "-out", t.TempDir()},
		"no off time":   {"-dry-run", "-plan", writePlan(t, `, {"id": "y", "kind": "port-block", "match": "`+media+`", "on": "1s"}`), "-out", t.TempDir()},
		"off at 0s":     {"-dry-run", "-plan", writePlan(t, `, {"id": "y", "kind": "port-block", "match": "`+media+`", "on": "0s", "off": "0s"}`), "-out", t.TempDir()},
		"unknown key":   {"-dry-run", "-plan", writePlan(t, `, {"id": "y", "kind": "port-block", "match": "`+media+`", "on": "1s", "off": "2s", "offf": "3s"}`), "-out", t.TempDir()},
		"off before on": {"-dry-run", "-plan", writePlan(t, `, {"id": "y", "kind": "port-block", "match": "`+media+`", "on": "20s", "off": "10s"}`), "-out", t.TempDir()},
		"trailing data": {"-dry-run", "-plan", trailing(t), "-out", t.TempDir()},
		"bad start":     {"-plan", writePlan(t, ""), "-out", t.TempDir(), "-state", t.TempDir(), "-start", "now"},
		"an argument":   {"-dry-run", "-plan", writePlan(t, ""), "-out", t.TempDir(), "more"},
	} {
		var stderr bytes.Buffer
		if rc := run(append([]string{"faults"}, args...), io.Discard, &stderr); rc != 2 || !strings.Contains(stderr.String(), "usage: g0run faults") {
			t.Errorf("%s: exit %d, stderr %s; want 2 and the usage", name, rc, stderr.String())
		}
	}
}

// withBuild makes labDeps give a current build.
func withBuild(t *testing.T) {
	old := labDeps
	t.Cleanup(func() { labDeps = old })
	labDeps = func(state string) g0b.Deps {
		d := defaultDeps(state)
		d.Build.BuildID = "lab-20261216T000000Z-a1b2"
		return d
	}
}

// TestFaultsOnHost runs a plan through nftclock on the lab host, here a
// shell that answers as nftclock -netlink does, from a start in the past
// so that nothing waits.
func TestFaultsOnHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withBuild(t)
	old := injectOnHost
	t.Cleanup(func() { injectOnHost = old })
	var state string
	injectOnHost = func(ctx context.Context, d g0b.Deps, dir string, inject func(*g0a.NFT) error) error {
		state = d.StateDir
		n, err := g0a.AttachNFT(ctx, func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error) {
			cmd := exec.CommandContext(ctx, "sh", "-c", `while read -r verb id rest; do
	case $verb in
	inject) echo "echo $id $rest # handle 9"; echo "inject $id 1000000000 1000500000" ;;
	list) echo 'rule handle 9 counter packets 12 bytes 2064 comment "dravoip:media-b"'; echo end ;;
	esac
done`)
			in, _ := cmd.StdinPipe()
			out, _ := cmd.StdoutPipe()
			return in, out, cmd.Wait, cmd.Start()
		}, g0b.LabTable, dir)
		if err != nil {
			return err
		}
		err = inject(n)
		_, cerr := n.Close()
		if err == nil {
			err = cerr
		}
		return err
	}
	out, dir := t.TempDir(), t.TempDir()
	start := time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	var stderr bytes.Buffer
	if rc := run([]string{"faults", "-plan", writePlan(t, ""), "-out", out, "-state", dir, "-start", start}, io.Discard, &stderr); rc != 0 {
		t.Fatalf("exit %d: %s", rc, stderr.String())
	}
	ins := records(t, out)
	if len(ins) != 2 || ins[0].NFTCounter == nil || ins[0].NFTCounter.After != 12 ||
		ins[1].Rule != `replace rule bridge dravoip_lab pre handle 9 `+strings.ReplaceAll(media, `\"`, `"`)+` counter comment "dravoip:media-b"` || state != dir {
		t.Errorf("records %+v in state %s", ins, state)
	}
}

// Without a current build nothing is injected: no lab table would be
// loaded again at the end.
func TestFaultsNoBuild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := injectOnHost
	t.Cleanup(func() { injectOnHost = old })
	injected := false
	injectOnHost = func(context.Context, g0b.Deps, string, func(*g0a.NFT) error) error {
		injected = true
		return nil
	}
	var stderr bytes.Buffer
	rc := run([]string{"faults", "-plan", writePlan(t, ""), "-out", t.TempDir(), "-state", t.TempDir()}, io.Discard, &stderr)
	if rc != 1 || injected || !strings.Contains(stderr.String(), "no current lab build") {
		t.Errorf("exit %d, injected %v, stderr %s; want 1, nothing injected and no current lab build", rc, injected, stderr.String())
	}
}
