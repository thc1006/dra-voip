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

package gatefault

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// labStubs are the lab's commands for gatefault-lab.sh: ssh runs the
// VM's command here, and ctr lists the faults image.
var labStubs = map[string]string{
	"ssh":     "#!/bin/bash\nwhile [[ $1 != -- ]]; do shift; done\nshift\n[[ $1 == 'sudo bash -s' ]] && exec bash -s\nexec bash -c \"$1\"\n",
	"ctr":     "#!/bin/sh\necho 'REF TYPE DIGEST SIZE'\necho \"$CTR_IMAGE application/vnd.oci.image.manifest.v1+json sha256:d1 10\"\n",
	"kubectl": "#!/bin/sh\nexit 0\n",
	"tcpdump": stubs["tcpdump"],
}

// labRun runs script after sourcing gatefault-lab.sh for case M16 with
// OUT_DIR out, a stage and a lab state of its own, and the stubs. It
// returns the output and the stage.
func labRun(t *testing.T, out, script string, env ...string) (string, string, error) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin, stage, state := t.TempDir(), t.TempDir(), t.TempDir()
	files := map[string]string{
		filepath.Join(stage, "images.env"):               "RELAY=localhost/dra-voip/voip-relay:c\nRELAY_FAULTS=localhost/dra-voip/voip-relay-faults:c\n",
		filepath.Join(stage, "relay-faults/voip-relay"):  "binary",
		filepath.Join(stage, "relay-faults/sbom.txt"):    "sbom",
		filepath.Join(stage, "commit"):                   "c0ffee\n",
		filepath.Join(stage, "gatefault-hold.sh"):        "the stage's helper",
		filepath.Join(stage, "bin/path"):                 "#!/bin/sh\necho \"$@\" >\"$OUT_ARGS\"\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(state, "builds/b1/ssh/id_ed25519"): "",
	}
	for name, s := range labStubs {
		files[filepath.Join(bin, name)] = s
	}
	for name, s := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", `source "$1/test/e2e/g2/gatefault-lab.sh" "$2"
`+script, "lab", repo, out)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "STAGE="+stage, "LAB_STATE="+state, "GATEFAULT_CASE=M16",
		"CTR_IMAGE=localhost/dra-voip/voip-relay-faults:c", "OUT_ARGS="+filepath.Join(out, "args"))
	cmd.Env = append(cmd.Env, env...)
	b, err := cmd.CombinedOutput()
	return string(b), stage, err
}

// lab_r takes the image's files and the commit from the stage, and the
// digest worker-a's containerd lists for RELAY_FAULTS.
func TestLabR(t *testing.T) {
	out := t.TempDir()
	if b, _, err := labRun(t, out, "mkdir -p \"$out/image\"\nlab_r\necho \"$helper\""); err != nil || !strings.Contains(b, "the stage's helper") {
		t.Fatalf("lab_r = %v, want the stage's helper:\n%s", err, b)
	}
	for name, want := range map[string]string{"image/digest": "sha256:d1\n", "image/voip-relay": "binary", "image/sbom.txt": "sbom", "commit": "c0ffee\n"} {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
	b, _, err := labRun(t, t.TempDir(), "mkdir -p \"$out/image\"\nlab_r", "CTR_IMAGE=localhost/dra-voip/voip-relay:c")
	if err == nil || !strings.Contains(b, "worker-a has no image localhost/dra-voip/voip-relay-faults:c") {
		t.Errorf("lab_r without the image = %v, want its fail:\n%s", err, b)
	}
}

// X is path lab-call's call, with the lab build's ssh files.
func TestLabXStart(t *testing.T) {
	out := t.TempDir()
	if b, _, err := labRun(t, out, "x_start 3"); err != nil {
		t.Fatalf("x_start = %v:\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "args"))
	if err != nil {
		t.Fatal(err)
	}
	if f := strings.Fields(string(b)); len(f) != 5 || f[0] != "lab-call" || f[1] != "-ssh" || !strings.HasSuffix(f[2], "/builds/b1/ssh") || f[3] != "-out" || f[4] != filepath.Join(out, "x-3") {
		t.Errorf("path %q, want lab-call -ssh BUILD/ssh -out OUT_DIR/x-3", b)
	}
}

// A lab run that fails after starting a capture stops tcpdump on R's VM
// by its PID file there.
func TestLabCaptureStoppedOnExit(t *testing.T) {
	out := t.TempDir()
	script := `trap drv_exit EXIT
pid_dir=$out
capture c.txt lo -A udp
cp "$out/gatefault-c.txt.pid" "$out/tcpdump.pid"
fail "an early way out"`
	if b, _, err := labRun(t, out, script); err == nil || !strings.Contains(b, "an early way out") {
		t.Fatalf("driver = %v, want the fail:\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "tcpdump.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
	defer tick.Stop()
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		select {
		case <-deadline:
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("tcpdump %d still runs after the driver exited", pid)
		case <-tick.C:
		}
	}
	if _, err := os.Stat(filepath.Join(out, "gatefault-c.txt.pid")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the PID file on R's VM: %v, want it removed", err)
	}
}

// M10, M11 and M17's before-child variant run on kind only.
func TestLabCases(t *testing.T) {
	for _, env := range [][]string{{"GATEFAULT_CASE=M10"}, {"GATEFAULT_CASE=M11"}, {"GATEFAULT_CASE="},
		{"GATEFAULT_CASE=M17", "GATEFAULT_VARIANT=before-child"}} {
		b, _, err := labRun(t, t.TempDir(), "", env...)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(b, "usage:") {
			t.Errorf("%q: %v, want exit 2 with the usage:\n%s", env, err, b)
		}
	}
}
