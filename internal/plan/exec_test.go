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

package plan

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNodeExecArgv(t *testing.T) {
	name, args := execArgv("podman", "kind-worker", []string{"sh", "-c", "x y"})
	if name != "podman" || !slices.Equal(args, []string{"exec", "-i", "kind-worker", "sh", "-c", "x y"}) {
		t.Errorf("podman: %s %q", name, args)
	}
	if _, err := NodeExec("docker"); err == nil {
		t.Error("NodeExec accepted docker")
	}
}

// TestNodeExecOverSSH runs a fake ssh that hands its command line to a
// shell, as sshd does, and a sudo that drops -n.
func TestNodeExecOverSSH(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{
		"ssh":  `[ "$1 $2 $3 $4" = "-o BatchMode=yes -- n1" ] || exit 9; exec sh -c "$5"`,
		"sudo": `[ "$1" = -n ] || exit 9; shift; exec "$@"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ex, err := NodeExec("ssh")
	if err != nil {
		t.Fatal(err)
	}
	out, err := ex(t.Context(), "n1", strings.NewReader("in"), "sh", "-c", `cat; printf ' %s|' "$@"`, "sh", "it's", "a b", "$HOME")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), "in it's| a b| $HOME|"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := ex(t.Context(), "n2", nil, "true"); err == nil || !strings.Contains(err.Error(), "ssh n2: exit status 9") {
		t.Errorf("wrong node: %v", err)
	}
}

// TestProbeScript runs the script preflight sends to each node, with a
// program on stdin that prints its own path and its arguments.
func TestProbeScript(t *testing.T) {
	cmd := exec.Command("sh", "-c", probeScript, "sh", "node-facts", "-counters", "a b,c")
	cmd.Stdin = strings.NewReader("#!/bin/sh\nprintf '%s|' \"$0\" \"$@\"\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "|"), "|")
	if len(got) != 4 || !slices.Equal(got[1:], []string{"node-facts", "-counters", "a b,c"}) {
		t.Fatalf("ran %q", got)
	}
	if _, err := os.Stat(got[0]); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("left the program at %s: %v", got[0], err)
	}
}
