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

package g3

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runD14Lab runs d14lab.sh with extra in its environment on a fake lab whose labctl
// boots worker-a again at each step and whose slice watch runs for 30 s,
// or ends at once with FAKE_WATCH_ENDS set. It returns the output
// directory, the lab's calls and the driver's error.
func runD14Lab(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	fake := t.TempDir()
	boot := filepath.Join(fake, "boot")
	kubectl := `boot=$(cat ` + boot + ` 2>/dev/null || echo 0)
case "$*" in
*"--watch"*) echo '{"type": "ADDED", "object": {}}'; [ -n "${FAKE_WATCH_ENDS:-}" ] || exec sleep 30 ;;
*"get endpointownerships"*) echo '{"items": [{"spec": {"owners": [{"nodeName": "worker-a"}], "blocks": [{"name": "b1"}]}}]}' ;;
*"get relayepochs"*) if [ -e ` + filepath.Join(fake, "relay") + ` ]; then echo '{"items": [{}]}'; else echo '{"items": []}'; fi ;;
*"get blockquarantines"*) if [ "$boot" = 2 ]; then echo '{"items": [{}]}'; else echo '{"items": []}'; fi ;;
*"get node worker-a"*) echo "boot-$boot" ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"logs -n dra-voip-system"*) echo "dravoip-event {\"kind\": \"register-result\", \"bootID\": \"boot-$boot\", \"data\": {}}" ;;
*"create -f"*) touch ` + filepath.Join(fake, "relay") + ` ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"resourceclaim -o json claim-1"*) echo '{"status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"get resourceslices -o json"*) echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{"name": "b1", "taints": [{"key": "k"}]}]}}]}' ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	state := strings.TrimPrefix(env[1], "LAB_STATE=")
	labfake.WriteFiles(t, map[string]string{filepath.Join(state, "bin", "current", "labctl"): `#!/bin/sh
echo "labctl $*" >>` + calls + `
[ "$1" = worker-revert ] && [ -n "${FAKE_REVERT_FAIL:-}" ] && exit 1
[ "$1" = worker-snapshot-delete ] || echo $(($(cat ` + boot + ` 2>/dev/null || echo 0) + 1)) >` + boot + `
echo '{"vm": "worker-a", "name": "d14", "op": "x"}'
`})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "d14lab.sh"), out)
	cmd.Env = append(append(os.Environ(), append(env, "D14_SETTLE=0")...), extra...)
	// A watch left running holds the output open past the driver's end.
	cmd.WaitDelay = 5 * time.Second
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return out, string(c), err
}

// d14lab.sh's disk variant snapshots worker-a before relay-1's grant and
// reverts it after, and leaves what the D14 judge reads.
func TestD14LabDisk(t *testing.T) {
	out, calls, err := runD14Lab(t, "D14_VARIANT=disk")
	if err != nil {
		t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"get relayepochs", "labctl worker-snapshot -state", "-vm worker-a -name d14 -lock-fd 3", "create -f",
		"get blockquarantines", "labctl worker-revert", "logs -n dra-voip-system", "get blockquarantines", "ssh sudo crictl ps -q --label io.kubernetes.pod.namespace=voip-ns1 --label io.kubernetes.pod.name=relay-1",
		"labctl worker-snapshot-delete"}
	if !labfake.InOrder(calls, want) {
		t.Errorf("d14lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	obs, err := D14(out)
	if err != nil || len(obs) != 3 {
		t.Errorf("D14() of d14lab.sh's disk run = %d observations, %v; want 3, nil", len(obs), err)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); err != nil {
		t.Errorf("d14lab.sh with the slice watch running: %v; want watch-whole", err)
	}
}

// A slice watch that ended early leaves no watch-whole.
func TestD14LabWatchEnded(t *testing.T) {
	out, calls, err := runD14Lab(t, "D14_VARIANT=disk", "FAKE_WATCH_ENDS=1")
	if err != nil {
		t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("d14lab.sh with the slice watch ended: stat watch-whole = %v, want it missing", err)
	}
}

// A failed revert still deletes the snapshot.
func TestD14LabDeletesSnapshot(t *testing.T) {
	_, calls, err := runD14Lab(t, "D14_VARIANT=disk", "FAKE_REVERT_FAIL=1")
	if err == nil || !strings.Contains(calls, "labctl worker-snapshot-delete") {
		t.Errorf("d14lab.sh with a failed revert: error %v, calls\n%s\nwant an error and the snapshot deleted", err, calls)
	}
}

func TestD14LabUnknownVariant(t *testing.T) {
	_, calls, err := runD14Lab(t, "D14_VARIANT=memory")
	if err == nil || calls != "" {
		t.Errorf("d14lab.sh with D14_VARIANT=memory: error %v, calls %q; want an error and no call", err, calls)
	}
}
