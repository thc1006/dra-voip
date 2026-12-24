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
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// offReport is resetprobe's report on a node without audit.
const offReport = `{"auditEnabled": false, "ops": null, "missing": ["nft_reset_obj", "nft_reset_rule", "nft_reset_setelem"]}`

func TestQ01(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		want         runjson.JudgmentResult
	}{
		{name: "audit off", report: offReport, want: "holds"},
		{name: "every record", report: `{"auditEnabled": true, "ops": ["nft_reset_obj", "nft_reset_rule", "nft_reset_setelem"], "missing": null}`, want: "holds"},
		{name: "a reset named neither", report: `{"auditEnabled": true, "ops": ["nft_reset_obj"], "missing": ["nft_reset_rule"]}`, want: "void"},
		{name: "a reset named both", report: `{"auditEnabled": true, "ops": ["nft_reset_obj"], "missing": ["nft_reset_obj", "nft_reset_rule", "nft_reset_setelem"]}`, want: "void"},
		{name: "an empty report", report: `{}`, want: "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "reset-worker-a.json"): offReport, filepath.Join(dir, "reset-worker-b.json"): tc.report})
			obs, err := Q01(dir)
			if err != nil || len(obs) != 1 || obs[0].Kind != "q01-audit" || obs[0].Result != tc.want {
				t.Errorf("Q01() = %+v, %v; want q01-audit %s", obs, err, tc.want)
			}
		})
	}
	if _, err := Q01(t.TempDir()); err == nil {
		t.Error("Q01() of a run without reports = nil error, want one")
	}
}

// q01lab.sh copies the stage's resetprobe to each worker and keeps what
// it prints there as root.
func TestQ01Lab(t *testing.T) {
	env, calls := labfake.Lab(t, "")
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + calls + `
echo '` + offReport + `'
`,
		filepath.Join(bin, "scp"): "#!/bin/sh\nshift $(($# - 2))\necho \"scp $*\" >>" + calls + "\n",
	})
	stage := strings.TrimPrefix(env[2], "STAGE=")
	for _, tc := range []struct {
		variant string
		want    int
	}{{variant: "audit", want: 0}, {variant: "x", want: 2}} {
		t.Run(tc.variant, func(t *testing.T) {
			out := t.TempDir()
			cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "q01lab.sh"), out)
			cmd.Env = append(append(os.Environ(), env...), "Q01_VARIANT="+tc.variant)
			b, err := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != tc.want {
				t.Fatalf("q01lab.sh %s exited %d, %v, want %d:\n%s", tc.variant, got, err, tc.want, b)
			}
			if tc.want != 0 {
				return
			}
			c, _ := os.ReadFile(calls)
			want := []string{"scp " + stage + "/bin/resetprobe dravoip@10.78.0.11:/tmp/resetprobe", "ssh dravoip@10.78.0.11 sudo /tmp/resetprobe",
				"scp " + stage + "/bin/resetprobe dravoip@10.78.0.12:/tmp/resetprobe", "ssh dravoip@10.78.0.12 sudo /tmp/resetprobe"}
			if !labfake.InOrder(string(c), want) {
				t.Errorf("q01lab.sh's calls are not %q in order:\n%s", want, c)
			}
			if obs, err := Q01(out); err != nil || len(obs) != 1 || obs[0].Result != "holds" {
				t.Errorf("Q01() of q01lab.sh's run = %+v, %v; want q01-audit holds", obs, err)
			}
		})
	}
}
