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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/labctl"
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

// withBuild makes labDeps give a current build and a clock that does not
// wait: a wait for a time still to come sends the process SIGINT and
// ends when the run's context does.
func withBuild(t *testing.T) {
	old := labDeps
	t.Cleanup(func() { labDeps = old })
	labDeps = func(state string) g0b.Deps {
		d := defaultDeps(state)
		d.Build.BuildID = "lab-20261216T000000Z-a1b2"
		d.Sleep = func(ctx context.Context, dt time.Duration) error {
			if dt <= 0 {
				return nil
			}
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		return d
	}
}

// fakeHost makes injectOnHost run nftclock on the lab host as a shell that
// answers as nftclock -netlink does, and returns the state directory it
// got, empty while it was not called.
func fakeHost(t *testing.T) *string {
	old := injectOnHost
	t.Cleanup(func() { injectOnHost = old })
	var state string
	injectOnHost = func(ctx context.Context, d g0b.Deps, dir string, inject func(*g0a.NFT) error) error {
		state = d.StateDir
		// As in InjectOnHost, nftclock outlives ctx.
		n, err := g0a.AttachNFT(context.WithoutCancel(ctx), func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error) {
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
	return &state
}

// TestFaultsOnHost runs a plan through nftclock on the lab host from a
// start in the past, so that nothing waits.
func TestFaultsOnHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withBuild(t)
	got := fakeHost(t)
	out, dir := t.TempDir(), t.TempDir()
	start := time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	var stderr bytes.Buffer
	if rc := run([]string{"faults", "-plan", writePlan(t, ""), "-out", out, "-state", dir, "-start", start}, io.Discard, &stderr); rc != 0 {
		t.Fatalf("exit %d: %s", rc, stderr.String())
	}
	ins := records(t, out)
	if len(ins) != 2 || ins[0].NFTCounter == nil || ins[0].NFTCounter.After != 12 ||
		ins[1].Rule != `replace rule bridge dravoip_lab pre handle 9 `+strings.ReplaceAll(media, `\"`, `"`)+` counter comment "dravoip:media-b"` || *got != dir {
		t.Errorf("records %+v in state %s", ins, *got)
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
	out := t.TempDir()
	rc := run([]string{"faults", "-plan", writePlan(t, ""), "-out", out, "-state", t.TempDir()}, io.Discard, &stderr)
	if rc != 1 || injected || !strings.Contains(stderr.String(), "no current lab build") {
		t.Errorf("exit %d, injected %v, stderr %s; want 1, nothing injected and no current lab build", rc, injected, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(out, "injections", "faults.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("faults.json of a run that injected nothing: %v; want none", err)
	}
}

// A run whose records cannot be written fails.
func TestFaultsRecordsUnwritable(t *testing.T) {
	for name, block := range map[string]string{"injections is a file": "injections", "faults.json is a directory": "injections/faults.json/x"} {
		out := t.TempDir()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(out, block)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, block), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		if rc := run([]string{"faults", "-dry-run", "-plan", writePlan(t, ""), "-out", out}, io.Discard, &stderr); rc != 1 {
			t.Errorf("%s: exit %d, %s; want 1", name, rc, stderr.String())
		}
	}
}

// A run that SIGINT ends while a drop is held still reads its count and
// writes the records it has.
func TestFaultsInterrupted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withBuild(t)
	fakeHost(t)
	out := t.TempDir()
	// The drop at 20s is due, its release at 95s is not.
	start := time.Now().Add(-30 * time.Second).Format(time.RFC3339Nano)
	var stderr bytes.Buffer
	rc := run([]string{"faults", "-plan", writePlan(t, ""), "-out", out, "-state", t.TempDir(), "-start", start}, io.Discard, &stderr)
	ins := records(t, out)
	if rc != 1 || len(ins) != 1 || ins[0].NFTCounter == nil || ins[0].NFTCounter.After != 12 {
		t.Errorf("exit %d, records %+v; want 1 and media-b with its count 12", rc, ins)
	}
}

// faults takes the lab lock, or the one its parent holds with -lock-fd.
func TestFaultsLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withBuild(t)
	got := fakeHost(t)
	start := time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	try := func(more ...string) (int, string) {
		*got = ""
		var stderr bytes.Buffer
		args := append([]string{"faults", "-plan", writePlan(t, ""), "-out", t.TempDir(), "-state", t.TempDir(), "-start", start}, more...)
		return run(args, io.Discard, &stderr), stderr.String()
	}
	lock, err := labctl.Lock("up", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if rc, stderr := try(); rc != 1 || !strings.Contains(stderr, "the lab is locked") || *got != "" {
		t.Errorf("lab locked by up: exit %d, %s, ran in %q; want 1 and nothing injected", rc, stderr, *got)
	}
	// fd 2 is not the lab lock.
	if rc, stderr := try("-lock-fd", "2"); rc != 1 || !strings.Contains(stderr, "not the lab lock") || *got != "" {
		t.Errorf("-lock-fd 2: exit %d, %s, ran in %q; want 1 and nothing injected", rc, stderr, *got)
	}
	if rc, stderr := try("-lock-fd", fmt.Sprint(lock.Fd())); rc != 0 || *got == "" {
		t.Errorf("-lock-fd of the held lock: exit %d, %s; want 0 and the steps injected", rc, stderr)
	}
}

// The plan that -cut prints is one that faults reads back.
func TestFaultsCut(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"faults", "-cut", "ua-b", "-media", "-off", "95s"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("faults -cut exited %d: %s", rc, stderr.String())
	}
	name := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(name, stdout.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	steps, err := readPlan(name)
	if err != nil || len(steps) != 3 || steps[0].ID != "bye-to-ua-b" || steps[2].Match != strings.ReplaceAll(media, `\"`, `"`) || steps[2].Off != 95*time.Second {
		t.Errorf("faults -cut printed %+v, %v; want ua-b's two BYE drops and the hold of its media until 95s", steps, err)
	}
	for _, args := range [][]string{{"-cut", "ua-b"}, {"-off", "95s"}, {"-cut", "ua-b", "-off", "95s", "-out", "o"}, {"-cut", "ua-b", "-off", "95s", "x"}} {
		if rc := run(append([]string{"faults"}, args...), io.Discard, io.Discard); rc != 2 {
			t.Errorf("faults %q exited %d, want 2", args, rc)
		}
	}
	if rc := run([]string{"faults", "-cut", "ua-x", "-off", "95s"}, io.Discard, io.Discard); rc != 1 {
		t.Errorf("faults -cut of an unknown UA exited %d, want 1", rc)
	}
}
