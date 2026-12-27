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
	"os/exec"
	"path/filepath"
	"testing"
)

// guide replaces only the words in <>, keeps the command's status and
// output, and marks a command that docs/operations.md does not have. Its
// white space may differ from the guide's. Of more than one line it stops at
// the first that fails, and its output may be longer than an argument.
func TestGuide(t *testing.T) {
	out, root := t.TempDir(), filepath.Join("..", "..", "..")
	cmd := exec.Command("bash", "-c", `set -o errexit -o nounset -o pipefail
root=$1 out=$2
fail() { echo "fail: $*"; exit 3; }
kubectl() { if [[ $1 == get ]]; then echo '{"items": []}'; elif [[ $1 == logs ]]; then printf '%0200000d' 0; else echo "kubectl $*"; [[ $1 != delete ]]; fi; }
export -f kubectl
. "$root/test/e2e/g3/o01lib.sh"
words=([node]=worker-a [request]=r1)
guide 'kubectl cordon <node>'
guide 'kubectl delete relaydrain <request>' || echo "status $?"
guide "kubectl get  relaydrains -o json |
  jq -r '.items[] | select(.spec.target.node == \"<node>\") | .metadata.name'"
guide 'kubectl taint <node>'
guide 'kubectl delete x
kubectl cordon x' || echo "status $?"
guide 'kubectl logs x' | wc -c
O01_POLL=0 expect 0 "node" false`, "_", root, out)
	b, err := cmd.CombinedOutput()
	if want := "kubectl cordon worker-a\nkubectl delete relaydrain r1\nstatus 1\nkubectl taint worker-a\nkubectl delete x\nstatus 1\n200001\nfail: no node within 0 s\n"; string(b) != want || cmd.ProcessState.ExitCode() != 3 {
		t.Fatalf("o01lib.sh printed %q and ended with %v, want %q and status 3", b, err, want)
	}
	cmds, err := readRecords[GuideCommand](out, "commands.jsonl")
	if err != nil || len(cmds) != 6 {
		t.Fatalf("commands.jsonl has %+v, %v; want 6 commands", cmds, err)
	}
	for i, want := range []GuideCommand{
		{Command: "kubectl cordon worker-a", Listed: true}, {Command: "kubectl delete relaydrain r1", Listed: true, RC: new(1)},
		{Listed: true}, {Command: "kubectl taint worker-a"}, {RC: new(1)}, {},
	} {
		if want.RC == nil {
			want.RC = new(0)
		}
		if c := cmds[i]; want.Command != "" && (c.Command != want.Command || c.Output != want.Command) || c.Listed != want.Listed || c.RC == nil || *c.RC != *want.RC || c.End < c.At {
			t.Errorf("command %d is %+v, want %+v", i, c, want)
		}
	}
}

// gone needs a list without the block: a kubectl that fails does not say
// that the block left.
func TestGone(t *testing.T) {
	for _, tt := range []struct {
		name, slices string
		want         int
	}{
		{"the block is there", `echo '{"items": [{"spec": {"driver": "dra.voip", "devices": [{"name": "b1"}]}}]}'`, 1},
		{"the block left", `echo '{"items": [{"spec": {"driver": "dra.voip", "devices": [{"name": "b2"}]}}]}'`, 0},
		{"no list", "return 1", 1},
	} {
		cmd := exec.Command("bash", "-c", `set -o nounset -o pipefail
root=$1 out=$2
fail() { exit 3; }
kubectl() { case $2 in resourceslices) `+tt.slices+` ;; *) echo '{"status": {"retiredBlocks": [{"name": "b1"}]}}' ;; esac; }
export -f kubectl
. "$root/test/e2e/g3/o01lib.sh"
words=([node]=worker-a [record]=r [block]=b1)
gone`, "_", filepath.Join("..", "..", ".."), t.TempDir())
		if b, err := cmd.Output(); cmd.ProcessState.ExitCode() != tt.want {
			t.Errorf("%s: gone ended with %v and %q, want status %d", tt.name, err, b, tt.want)
		}
	}
}
