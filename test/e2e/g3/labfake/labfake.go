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

// Package labfake is a lab of fakes for the tests of lab drivers.
package labfake

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// WriteFiles writes executable files by name. No other goroutine forks
// while one is open: the child would hold it open for writing until it
// execs, and Linux does not start such a file.
func WriteFiles(t testing.TB, files map[string]string) {
	t.Helper()
	for name, b := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		syscall.ForkLock.RLock()
		err := os.WriteFile(name, []byte(b), 0o755)
		syscall.ForkLock.RUnlock()
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Lab is a state whose build is b1, and kubectl, ssh and scp that log
// their arguments to calls, kubectl running the shell code kubectl after
// that, such as a case on its arguments that answers a read. The host's
// journal and its qemu processes are fakes too. env is a driver's
// environment on it: PATH first, then LAB_STATE, STAGE and KUBECONFIG.
func Lab(t testing.TB, kubectl string) (env []string, calls string) {
	t.Helper()
	state, bin := t.TempDir(), t.TempDir()
	calls = filepath.Join(state, "calls")
	WriteFiles(t, map[string]string{
		filepath.Join(state, "current"):    "b1\n",
		filepath.Join(bin, "kubectl"):      "#!/bin/sh\necho \"kubectl $*\" >>" + calls + "\n" + kubectl,
		filepath.Join(bin, "ssh"):          "#!/bin/sh\nshift $(($# - 1))\necho \"ssh $1\" >>" + calls + "\ncat >/dev/null\n",
		filepath.Join(bin, "scp"):          "#!/bin/sh\necho \"scp\" >>" + calls + "\n",
		filepath.Join(state, "stage", "x"): "",
		filepath.Join(bin, "journalctl"):   "#!/bin/sh\necho \"journalctl $*\" | tee -a " + calls + "\n",
		filepath.Join(bin, "ps"): `#!/bin/sh
case "$*" in *"-C qemu-system-x86") echo "ps $*" | tee -a ` + calls + `; exit ;; esac
PATH=${PATH#*:}
exec ps "$@"
`,
	})
	return []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "LAB_STATE=" + state,
		"STAGE=" + filepath.Join(state, "stage"), "KUBECONFIG=" + filepath.Join(state, "builds", "b1", "kubeconfig")}, calls
}

// FastSleep is a driver's environment in which its bash sleeps a tenth of
// each second, which SECONDS then counts whole. wait_for's limits stay real
// seconds, so that a busy host does not miss one.
func FastSleep(t testing.TB) string {
	t.Helper()
	env := filepath.Join(t.TempDir(), "sleep.sh")
	WriteFiles(t, map[string]string{env: `sleep() {
  command sleep "$(($1 / 10)).$(($1 % 10))"
  [[ ${FUNCNAME[1]-} == wait_for ]] || SECONDS=$((SECONDS + $1))
}
`})
	return "BASH_ENV=" + env
}

// InOrder reports whether each of want is in s after the one before it.
func InOrder(s string, want []string) bool {
	for _, w := range want {
		i := strings.Index(s, w)
		if i < 0 {
			return false
		}
		s = s[i+len(w):]
	}
	return true
}
