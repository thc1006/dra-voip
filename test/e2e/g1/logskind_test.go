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

	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// TestSaveLogs saves the logs again after a judge read them, with a fake
// kubectl whose logs grow by a line each time.
func TestSaveLogs(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$*" in
*" get "*) echo '{"items":[{"metadata":{"labels":{"app.kubernetes.io/name":"voip-controller"}},"spec":{"nodeName":"cp"}}]}' ;;
*" logs "*) echo line >>"$0.log" && cat "$0.log" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := &caseRun{t: t, c: &kind.Cluster{Root: bin, Dir: bin}, r: &VariantRun{}, dir: t.TempDir()}
	k.logs()
	k.saveLogs("end-")
	for name, want := range map[string]string{"voip-controller-cp": "line\n", "end-voip-controller-cp": "line\nline\n"} {
		if b, err := os.ReadFile(filepath.Join(k.dir, "logs", name+".log")); err != nil || string(b) != want {
			t.Errorf("%s.log holds %q, %v, want %q", name, b, err, want)
		}
	}
	if len(k.r.Files) != 2 {
		t.Errorf("run.json lists %d files, want 2", len(k.r.Files))
	}
}
