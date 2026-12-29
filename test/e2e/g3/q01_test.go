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
const offReport = `{"auditEnabled": false, "ops": [], "missing": ["nft_reset_obj", "nft_reset_rule", "nft_reset_setelem"]}`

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

// q01Window and q01Left are dra-voip-node's events of block b1 in a
// reset run: its quiet window at realtime 100, and at 400 its move out
// of Cleaning, to the state that q01Left is given.
const q01Window = `dravoip-event {"seq":1,"realtime":100,"kind":"quiet-window","data":{"block":"b1","base":1500}}` + "\n"

func q01Left(to string) string {
	return `dravoip-event {"seq":2,"realtime":400,"kind":"block-state","data":{"block":"b1","from":"Cleaning","to":"` + to + `"}}` + "\n"
}

func TestQ01Reset(t *testing.T) {
	available := `dravoip-event {"seq":3,"realtime":900,"kind":"block-state","data":{"block":"b1","from":"Cooling","to":"Available"}}` + "\n"
	for _, tc := range []struct {
		name, log, reset string
		want             runjson.JudgmentResult
	}{
		{name: "quarantined", log: q01Window + q01Left("Quarantined"), reset: "200\n300\n", want: "holds"},
		{name: "available", log: q01Window + q01Left("Cooling") + available, reset: "200\n300\n", want: "holds"},
		{name: "no window", log: q01Left("Quarantined"), reset: "200\n300\n", want: "void"},
		{name: "another block's window", log: strings.Replace(q01Window, "b1", "b2", 1) + q01Left("Quarantined"), reset: "200\n300\n", want: "void"},
		{name: "reset before the window", log: q01Window + q01Left("Quarantined"), reset: "50\n150\n", want: "void"},
		{name: "reset after Cleaning", log: q01Window + q01Left("Quarantined"), reset: "350\n450\n", want: "void"},
		{name: "base 0", log: strings.Replace(q01Window, "1500", "0", 1) + q01Left("Quarantined"), reset: "200\n300\n", want: "void"},
		{name: "base 0 of a window started again", log: q01Window + strings.NewReplacer("100", "150", "1500", "0").Replace(q01Window) + q01Left("Quarantined"),
			reset: "200\n300\n", want: "void"},
		{name: "no end", log: q01Window + q01Left("Cooling"), reset: "200\n300\n", want: "void"},
		{name: "no reset", log: q01Window + q01Left("Quarantined"), reset: "", want: "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "reset")
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "block"): "b1\n", filepath.Join(dir, "node-worker-a.log"): tc.log,
				filepath.Join(dir, "reset.txt"): tc.reset})
			obs, err := Q01(dir)
			if err != nil || len(obs) != 1 || obs[0].Kind != "q01-reset" || obs[0].Result != tc.want {
				t.Errorf("Q01() = %+v, %v; want q01-reset %s", obs, err, tc.want)
			}
		})
	}
}

// runQ01Lab runs q01lab.sh with Q01_VARIANT=variant on a fake lab whose
// relay-1 gets block b1 and is a candidate at once. Once relay-1 is
// deleted, dra-voip-node logs b1's quiet window; once ssh resets the
// counters, at realtimes 200 to 300 as the VM's date prints them, b1 is
// Quarantined. resetprobe prints offReport. It returns the run's
// directory, named for the variant, the lab's calls with the stage's
// path as STAGE, and the exit status.
func runQ01Lab(t *testing.T, variant string) (string, string, int) {
	t.Helper()
	fake := t.TempDir()
	env, calls := labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"delete -n voip-ns1 pod/relay-1"*) touch `+fake+`/deleted ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"logs -n dra-voip-system pod/node-a"*)
  if [ -e `+fake+`/reset ]; then printf '%s' '`+q01Window+q01Left("Quarantined")+`'
  elif [ -e `+fake+`/deleted ]; then printf '%s' '`+q01Window+`'; fi ;;
*) echo '{}' ;;
esac
`)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + calls + `
case "$1" in
*resetprobe*) echo '` + offReport + `' ;;
*"nft reset"*) touch ` + fake + `/reset && printf '200\n300\n' ;;
esac
`,
		filepath.Join(bin, "scp"):                            "#!/bin/sh\nshift $(($# - 2))\necho \"scp $*\" >>" + calls + "\n",
		filepath.Join(stage, "bin", "g0run"):                 "#!/bin/sh\necho \"g0run $1 $2\" >>" + calls + "\n",
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"runID": "g3-reset"}`,
	})
	out := filepath.Join(t.TempDir(), variant)
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "q01lab.sh"), out)
	cmd.Env = append(append(os.Environ(), env...), "Q01_VARIANT="+variant)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	c, _ := os.ReadFile(calls)
	return out, strings.ReplaceAll(string(c), stage, "STAGE"), cmd.ProcessState.ExitCode()
}

// q01lab.sh copies the stage's resetprobe to each worker and keeps what
// it prints there as root in audit, and resets worker-a's counters in
// the quiet window of relay-1's block in reset.
func TestQ01Lab(t *testing.T) {
	for _, tc := range []struct {
		variant string
		want    []string
		kind    string
	}{
		{variant: "audit", want: []string{"scp STAGE/bin/resetprobe dravoip@10.78.0.11:/tmp/resetprobe", "ssh dravoip@10.78.0.11 sudo /tmp/resetprobe",
			"scp STAGE/bin/resetprobe dravoip@10.78.0.12:/tmp/resetprobe", "ssh dravoip@10.78.0.12 sudo /tmp/resetprobe"}, kind: "q01-audit"},
		{variant: "reset", want: []string{"create -f -", "resourceclaim -o json claim-1", "g0run lab m01", "delete -n voip-ns1 pod/relay-1",
			"logs -n dra-voip-system pod/node-a", "ssh dravoip@10.78.0.11 date +%s%N && sudo nft reset counters table inet dravoip",
			"logs -n dra-voip-system pod/node-a"}, kind: "q01-reset"},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			out, calls, code := runQ01Lab(t, tc.variant)
			if code != 0 || !labfake.InOrder(calls, tc.want) {
				t.Errorf("q01lab.sh exited %d with calls\n%s\nwant 0 and %q in order", code, calls, tc.want)
			}
			if obs, err := Q01(out); err != nil || len(obs) != 1 || obs[0].Kind != tc.kind || obs[0].Result != "holds" {
				t.Errorf("Q01() of q01lab.sh's run = %+v, %v; want %s holds", obs, err, tc.kind)
			}
		})
	}
	if _, _, code := runQ01Lab(t, "x"); code != 2 {
		t.Errorf("q01lab.sh with Q01_VARIANT=x exited %d, want 2", code)
	}
}
