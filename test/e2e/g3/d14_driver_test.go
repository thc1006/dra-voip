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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// d14Demo stands in for hack/demo/demo.sh: a cluster that is there, waits
// of 2 s, node_logs with its one call of kubectl logs, and nodes_watch and
// nodes_unwatch as they are in the demo.sh that DEMO names.
const d14Demo = `out=$1 runtime=true worker=w ns=n kubectl=(kubectl)
step() { echo "$1" >>"$out/steps.txt"; }
fail() { echo "$*" >&2; exit 1; }
sleep() { :; }
wait_for() { local i; for i in {1..20}; do if "${@:3}" >/dev/null; then return; fi; command sleep .1; done; fail "no $2"; }
up() { :; }
blocks() { :; }
add_relay() { :; }
epoch() { :; }
snapshot() { :; }
eval "$(sed -n '/^nodes_.*() {/,/^}/p' "$DEMO")"
slice() { echo '{"spec":{"devices":[{"name":"b1","taints":[{}]}]}}'; }
claim() { echo '{"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}'; }
node_logs() { kubectl logs all >/dev/null; }
`

// d14Kubectl has dra-voip-node on w unless it was patched off. With
// FAKE_NOT_BACK its container waits from the second time it is let back
// on. The calls of logs that FAKE_LOG_FAIL numbers fail after a line, or
// after nothing with FAKE_LOG_NONE. A get of the slices returns version
// FAKE_VERSION and one of the Node FAKE_NODE_VERSION, both 1 by default.
const d14Kubectl = `#!/bin/bash
nth() { echo >>"$FAKE/$1"; wc -l <"$FAKE/$1"; }
case "$*" in
*NotIn*) touch "$FAKE/off" ;;
*'"affinity":null'*) rm "$FAKE/off"; nth back >/dev/null ;;
*"get pods"*)
  state=running
  [[ -z ${FAKE_NOT_BACK:-} || $(cat "$FAKE/back" 2>/dev/null | wc -l) != 2 ]] || state=waiting
  if [[ -e $FAKE/off ]]; then echo '{"items":[]}'; else
    echo '{"items":[{"metadata":{"name":"node-a"},"spec":{"containers":[{"image":"i"}]},"status":{"containerStatuses":[{"state":{"'$state'":{}}}]}}]}'
  fi ;;
*--watch*) echo '{"type":"ADDED","object":{"metadata":{"uid":"u","resourceVersion":"1"}}}'; exec sleep 30 ;;
*"get resourceslices --field-selector spec.nodeName=w -o json --request-timeout=10s"*) echo '{"items":[{"metadata":{"uid":"u","resourceVersion":"'"${FAKE_VERSION:-1}"'"}}]}' ;;
*"get nodes w -o json --request-timeout=10s"*) echo '{"metadata":{"uid":"u","resourceVersion":"'"${FAKE_NODE_VERSION:-1}"'"}}' ;;
*"get endpointownerships"*) echo '{"items":[{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]}}]}' ;;
*"pod relay-1 -o json"*) echo '{"status":{"phase":"Failed"}}' ;;
logs*) [[ -n ${FAKE_LOG_NONE:-} ]] || echo line; [[ " ${FAKE_LOG_FAIL:-} " != *" $(nth logs) "* ]] ;;
*) echo '{"items":[{}]}' ;;
esac
`

// d14.sh stops at a log of dra-voip-node that it could not read, unless
// dra-voip-node did not come back.
func TestD14Driver(t *testing.T) {
	driver, err := os.ReadFile("d14.sh")
	if err != nil {
		t.Fatal(err)
	}
	watchlib, err := os.ReadFile("watchlib.sh")
	if err != nil {
		t.Fatal(err)
	}
	demo, err := filepath.Abs("../../../hack/demo/demo.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		env      []string
		log      string // which of node-after.log and its part there is
		back, ok bool
		behind   bool // the watch lacks the slice's last version
		nodeLate bool // the Node's watch lacks its last version
	}{
		{name: "back", log: "node-after.log", back: true, ok: true},
		{name: "back, the watch behind", env: []string{"FAKE_VERSION=2"}, log: "node-after.log", back: true, ok: true, behind: true},
		{name: "back, the Node's watch behind", env: []string{"FAKE_NODE_VERSION=2"}, log: "node-after.log", back: true, ok: true, nodeLate: true},
		{name: "back, its log cut", env: []string{"FAKE_LOG_FAIL=1"}, log: "node-after.log.part", back: true},
		{name: "back, no log", env: []string{"FAKE_LOG_FAIL=1", "FAKE_LOG_NONE=1"}, log: "node-after.log.part", back: true},
		{name: "back, the nodes' logs cut", env: []string{"FAKE_LOG_FAIL=2"}, log: "node-after.log", back: true},
		{name: "not back", env: []string{"FAKE_NOT_BACK=1", "FAKE_LOG_FAIL=2"}, log: "node-after.log", ok: true},
		{name: "not back, its log cut", env: []string{"FAKE_NOT_BACK=1", "FAKE_LOG_FAIL=1 2"}, log: "node-after.log.part", ok: true},
		{name: "not back, no log", env: []string{"FAKE_NOT_BACK=1", "FAKE_LOG_FAIL=1 2", "FAKE_LOG_NONE=1"}, log: "node-after.log", ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, out, fake := t.TempDir(), t.TempDir(), t.TempDir()
			for _, d := range []string{"bin", "hack/demo", "test/e2e/g3"} {
				if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			d14 := filepath.Join(root, "test/e2e/g3/d14.sh")
			labfake.WriteFiles(t, map[string]string{d14: string(driver), filepath.Join(root, "hack/demo/demo.sh"): d14Demo, filepath.Join(root, "bin/kubectl"): d14Kubectl, filepath.Join(root, "test/e2e/g3/watchlib.sh"): string(watchlib)})
			cmd := exec.Command(d14, out)
			cmd.Env = append(append(os.Environ(), "FAKE="+fake, "DEMO="+demo, "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH")), tc.env...)
			b, err := cmd.CombinedOutput()
			steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
			if done := strings.HasSuffix(string(steps), "done\n"); (err == nil) != tc.ok || done != tc.ok {
				t.Errorf("d14.sh: %v, done %t; want it to end well %t\n%s", err, done, tc.ok, b)
			}
			if part := tc.ok && tc.log != "node-after.log"; strings.Contains(string(steps), "node-after.log.part") != part {
				t.Errorf("steps.txt is %q, want it to name the part %t", steps, part)
			}
			for _, f := range []string{"node-after.log", "node-after.log.part"} {
				if _, err := os.Stat(filepath.Join(out, f)); (err == nil) != (f == tc.log) {
					t.Errorf("%s: %v, want only %s there", f, err, tc.log)
				}
			}
			if _, err := os.Stat(filepath.Join(out, "node-back")); (err == nil) != tc.back {
				t.Errorf("node-back: %v, want it there %t", err, tc.back)
			}
			if _, err := os.Stat(filepath.Join(out, "eo-after.json")); err != nil {
				t.Error(err)
			}
			if _, err := os.Stat(filepath.Join(out, "watch-whole")); (err == nil) == tc.behind {
				t.Errorf("watch-whole: %v, want it there %t", err, !tc.behind)
			}
			if _, err := os.Stat(filepath.Join(out, "nodes-whole")); (err == nil) == tc.nodeLate {
				t.Errorf("nodes-whole: %v, want it there %t", err, !tc.nodeLate)
			}
			if b, err := os.ReadFile(filepath.Join(out, "variant")); err != nil || string(b) != "before-grant\n" {
				t.Errorf("variant holds %q, %v; want before-grant", b, err)
			}
		})
	}
}
