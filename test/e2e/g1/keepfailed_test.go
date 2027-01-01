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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// TestKeepFailed runs keepFailed in a child test against fake helm and
// kubectl and a runtime whose exec fails, as on a broken worker: the
// child fails at the kubelet's journal, after the helm history, the
// snapshot and the logs are saved, those of two dra-voip-node Pods on one
// worker included.
func TestKeepFailed(t *testing.T) {
	dir := t.TempDir()
	fakes := map[string]string{
		"hack/fetch-helm.sh": "#!/bin/bash\nversions=(v9.9.9)\n[[ $0 == bash ]] || dirname \"$0\"\n",
		"hack/v9.9.9/helm":   "#!/bin/sh\necho 'REVISION 1 deployed'\n",
		"bin/kubectl": `#!/bin/sh
case "$*" in
*' get -A '*) echo '{"kind":"List","items":[]}' ;;
*' -n dra-voip-system pods') echo '{"items":[{"metadata":{"name":"c","labels":{"app.kubernetes.io/name":"voip-controller"}},"spec":{"nodeName":"w"}},
  {"metadata":{"name":"old","labels":{"app.kubernetes.io/name":"dra-voip-node"}},"spec":{"nodeName":"w"}},
  {"metadata":{"name":"new","labels":{"app.kubernetes.io/name":"dra-voip-node"}},"spec":{"nodeName":"w"}}]}' ;;
*' logs '*) echo "log of $6" ;;
*) exit 2 ;;
esac
`,
		"bin/brokenrt": "#!/bin/sh\nexit 125\n",
	}
	for name, body := range fakes {
		p := filepath.Join(dir, "root", name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "out")
	cmd := exec.Command(os.Args[0], "-test.run=^TestKeepFailedChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "DRAVOIP_KEEP_FAILED_CHILD="+dir, "PATH="+filepath.Join(dir, "root", "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	b, err := cmd.CombinedOutput()
	if err == nil {
		t.Errorf("child passed; want it stopped at the broken worker:\n%s", b)
	}
	if h, err := os.ReadFile(filepath.Join(out, "helm-history.txt")); err != nil || string(h) != "REVISION 1 deployed\n" {
		t.Errorf("helm-history.txt = %q, %v; want the history of the pinned helm:\n%s", h, err, b)
	}
	for _, f := range []string{"snapshots/failed.json", "logs/voip-controller-w.log"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Errorf("%s: %v; want it saved before the broken worker stops the cleanup:\n%s", f, err, b)
		}
	}
	for _, pod := range []string{"old", "new"} {
		if log, err := os.ReadFile(filepath.Join(out, "logs", pod+".log")); err != nil || string(log) != "log of "+pod+"\n" {
			t.Errorf("logs/%s.log = %q, %v; want that Pod's log:\n%s", pod, log, err, b)
		}
	}
}

func TestKeepFailedChild(t *testing.T) {
	dir := os.Getenv("DRAVOIP_KEEP_FAILED_CHILD")
	if dir == "" {
		t.Skip("run by TestKeepFailed")
	}
	c := &kind.Cluster{Root: filepath.Join(dir, "root"), Dir: dir, Runtime: "brokenrt", Workers: []string{"w"}}
	k := &caseRun{t: t, c: c, r: &VariantRun{}, dir: filepath.Join(dir, "out")}
	k.keepFailed()
}
