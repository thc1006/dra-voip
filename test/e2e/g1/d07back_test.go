//go:build e2e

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

package g1

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// backKubectl answers nodeBack: dra-voip-node's Pod is on the node $DELAY
// seconds after the DaemonSet is patched, and its status has the container
// start 240 s after the patch.
const backKubectl = `#!/bin/bash
cd "$(dirname "$0")"
case "$*" in
*"get --watch"*)
  echo '{"type":"ADDED","object":{"kind":"Node","metadata":{"name":"w"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}}'
  exec sleep 1000 ;;
*patch*) date +%s >patched ;;
*rollout*) touch settled ;;
*daemonset*) echo '{"spec":{"template":{"spec":{"containers":[{"image":"i"}]}}}}' ;;
*pods*)
  at=$(cat patched)
  if (($(date +%s) - at < DELAY)); then echo '{"items":[]}'; exit; fi
  printf '{"items":[{"status":{"containerStatuses":[{"state":{"running":{"startedAt":"%s"}}}]}}]}' "$(date -u -d "@$((at + 240))" +%FT%TZ)" ;;
esac
`

// The 180 s count from when dra-voip-node is let back, also when its Pod
// is on the node at once.
func TestNodeBackLate(t *testing.T) {
	for _, delay := range []string{"0", "3"} {
		t.Run(delay, func(t *testing.T) {
			dir := t.TempDir()
			for name, s := range map[string]string{"kubectl": backKubectl, "runtime": "#!/bin/sh\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("DELAY", delay)
			k := &caseRun{t: t, c: &kind.Cluster{Root: dir, Dir: dir, Runtime: filepath.Join(dir, "runtime")}, r: &VariantRun{}, dir: dir}
			start := time.Now()
			r := recovered()
			r.Return = k.nodeBack("w")
			if d := time.Since(start); d > time.Minute {
				t.Errorf("nodeBack took %s to see a container that had started", d)
			}
			if _, err := os.Stat(filepath.Join(dir, "settled")); err != nil {
				t.Error("nodeBack did not wait for the roll-out")
			}
			v := VariantRun{Observations: JudgeRecovery(r, Exit{})}
			if v.Judge(); v.Verdict.Value != "FAIL" {
				t.Errorf("started %s after it was let back: %s %q, want FAIL", r.Return.Started.Sub(r.Return.Back), v.Verdict.Value, v.Verdict.Reasons)
			}
		})
	}
}
