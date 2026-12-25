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
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// m07Pods is Kamailio's Pod with uid on cp, whose containers restarted n
// times, with ready as the status of its Ready condition.
func m07Pods(uid, ready string, n int) string {
	return fmt.Sprintf(`{"items": [{"metadata": {"uid": %q}, "spec": {"nodeName": "cp"}, "status": {"conditions": [{"type": "Ready", "status": %q}],
  "containerStatuses": [{"name": "postgres"}, {"name": "kamailio", "restartCount": %d}]}}]}`, uid, ready, n)
}

// m07Dialog is a dialog as kamcmd dlg.list lists it.
func m07Dialog(id, dra string) string {
	return "{\n\th_entry: 1\n\tcall-id: " + id + "\n\tstate: 4\n\tvariables: {\n\t\t{\n\t\t\tdra: " + dra + "\n\t\t}\n\t}\n}\n"
}

// m07Run is the run.json, after edit, of a call that relay-1 answered at
// start, in seconds since the epoch, with its BYE at end and its delete a
// second later.
func m07Run(t *testing.T, start, end int64, edit func(*runjson.Run)) string {
	t.Helper()
	bye := time.Unix(end, 0)
	r := replacement().Call
	r.NGRequests = []runjson.NGRequest{{At: time.Unix(start, 0), Relay: "relay-1", Command: "answer"}, {At: bye.Add(time.Second), Relay: "relay-1", Command: "delete"}}
	r.CaptureHealth = []runjson.CaptureHealth{{}, {Stop: runjson.StopHealth{IntervalEnd: &bye}}}
	if edit != nil {
		edit(&r)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestM07(t *testing.T) {
	two := m07Dialog("c1", "1001:claim-1:e1:") + m07Dialog("c2", "1002:claim-2:e2:")
	one := m07Dialog("c2", "1002:claim-2:e2:")
	const killed, listed = "kill\t1010\nsigterm\t1010\n", "kill\t1010\nsigterm\t1010\nready\t1030\nlisted\t1031\n"
	restarted := m07Pods("p1", "True", 1)
	for _, tc := range []struct {
		name, pods, before, after, marks string
		end                              int64
		edit                             func(*runjson.Run)
		want                             string
	}{
		{"kept", restarted, two, two, listed, 1120, nil, "holds holds holds holds holds"},
		{"a dialog lost", restarted, two, one, listed, 1120, nil, "holds holds fail holds holds"},
		{"an epoch changed", restarted, two, strings.Replace(two, ":e2:", ":e3:", 1), listed, 1120, nil, "holds holds fail holds holds"},
		{"listed after the call's end", restarted, two, one, listed, 1025, nil, "holds holds void void void"},
		{"listed between the BYE and the delete", restarted, two, strings.ReplaceAll(two, "dra: ", "x: "), listed, 1031, nil, "holds holds void void void"},
		{"Ready and then not", m07Pods("p1", "False", 1), two, two, listed, 1120, nil, "holds void holds holds holds"},
		{"the call ended before the restart", restarted, two, one, listed, 1005, nil, "holds holds void void void"},
		{"the capture lost packets", restarted, two, one, listed, 1120,
			func(r *runjson.Run) { r.Smoke = append(r.Smoke, runjson.SmokeCheck{Name: "capture drops"}) }, "holds holds void void void"},
		{"media lost", restarted, two, two, listed, 1120,
			func(r *runjson.Run) { r.Directions[0].Loss.EndToEnd.Lost = 3 }, "holds holds holds fail holds"},
		{"Kamailio logged a failure", restarted, two, two, listed, 1120,
			func(r *runjson.Run) { r.Smoke = append(r.Smoke, runjson.SmokeCheck{Name: "kamailio log"}) }, "holds holds holds fail holds"},
		{"the delete at another relay", restarted, two, two, listed, 1120,
			func(r *runjson.Run) { r.NGRequests[1].Relay = "relay-2" }, "holds holds holds holds fail"},
		{"never Ready again", m07Pods("p1", "False", 1), two, "", killed, 1120, nil, "holds fail void void void"},
		{"container not started again", m07Pods("p1", "False", 0), two, "", killed, 1120, nil, "holds fail void void void"},
		{"Ready after the wait", restarted, two, "", killed, 1120, nil, "holds void void void void"},
		{"no dialog before", restarted, "", two, listed, 1120, nil, "void holds holds holds holds"},
		{"not restarted", m07Pods("p1", "True", 0), two, "", killed, 1120, nil, "void void void void void"},
		{"the other signal", restarted, two, two, strings.Replace(listed, "sigterm", "sigkill", 1), 1120, nil, "void holds holds holds holds"},
		{"a new Pod", m07Pods("p2", "False", 1), two, "", killed, 1120, nil, "void void void void void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "sigterm")
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "kamailio-before.json"): m07Pods("p1", "True", 0),
				filepath.Join(dir, "kamailio-after.json"): tc.pods, filepath.Join(dir, "dialogs-before.txt"): tc.before,
				filepath.Join(dir, "dialogs-after.txt"): tc.after, filepath.Join(dir, "marks.tsv"): tc.marks,
				filepath.Join(dir, "call", "run.json"): m07Run(t, 1000, tc.end, tc.edit)})
			wantM07(t, dir, tc.want)
		})
	}
}

// wantM07 checks the results of what M07 finds in dir, in its order.
func wantM07(t *testing.T, dir, want string) {
	t.Helper()
	obs, err := M07(dir)
	var got []string
	for _, o := range obs {
		got = append(got, string(o.Result))
	}
	if err != nil || strings.Join(got, " ") != want {
		t.Errorf("M07() = %+v, %v; want %s", obs, err, want)
	}
}

// m07lab.sh kills Kamailio's oldest process on the VM of its node with
// the variant's signal once relay-1 carries the call and relay-2 is
// listed, and lists the dialogs before the kill and after the Pod is
// Ready again. On the fake lab, Kamailio runs on cp, and its Pod has
// restarted once after the kill, or is not Ready again.
func TestM07Lab(t *testing.T) {
	for _, tc := range []struct {
		name, variant, ready, want string
	}{{"sigterm", "sigterm", "True", "holds holds holds holds holds"}, {"sigkill", "sigkill", "True", "holds holds holds holds holds"},
		{"never Ready", "sigkill", "False", "holds fail void void void"}} {
		t.Run(tc.name, func(t *testing.T) {
			fake := t.TempDir()
			env, calls := labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"pod relay-2 -o jsonpath"*) echo claim-2 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"resourceclaim -o json claim-2"*) echo '{"metadata": {"uid": "u2"}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true}, "status": {"readBack": "Matched"}},
  {"spec": {"claimUID": "u2", "candidate": true}, "status": {"readBack": "Matched"}}]}' ;;
*"logs -n voip-ns1 relay-1 -c relay"*) for i in 1 2 3 4; do echo "Confirmed peer address"; done ;;
*"get pods -n kamailio"*)
  if [ -e `+fake+`/killed ]; then echo '`+m07Pods("p1", tc.ready, 1)+`'; else echo '`+m07Pods("p1", "True", 0)+`'; fi ;;
*"kamcmd dlg.list"*) printf '`+strings.ReplaceAll(m07Dialog("c1", "1001:u1:e1:"), "\n", `\n`)+`' ;;
*"get node"*) echo 10.78.0.10 ;;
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
case "$1" in *pkill*) touch ` + fake + `/killed ;; esac
`,
				filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $1 $2\" >>" + calls + "\nmkdir -p \"$6\" && cat >\"$6/run.json\" <<'EOF'\n" +
					m07Run(t, 0, 4e9, nil) + "\nEOF\n",
				filepath.Join(state, "builds", "b1", "needs-revert"): `{"runID": "g3-m07"}`,
			})
			out := filepath.Join(t.TempDir(), tc.variant)
			if err := os.Mkdir(out, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "m07lab.sh"), out)
			cmd.Env = append(append(os.Environ(), env...), "M07_VARIANT="+tc.variant, "M07_READY_WITHIN=1")
			b, err := cmd.CombinedOutput()
			c, _ := os.ReadFile(calls)
			// g0run runs beside the driver, so its line may come later.
			want := []string{"logs -n voip-ns1 relay-1 -c relay", "create -f -", "get pods -n kamailio", "kamcmd dlg.list",
				"ssh dravoip@10.78.0.10 sudo pkill -" + strings.ToUpper(tc.variant) + " -o -x kamailio", "get pods -n kamailio"}
			if tc.ready == "True" {
				want = append(want, "kamcmd dlg.list")
			}
			if err != nil || !labfake.InOrder(string(c), want) || !strings.Contains(string(c), "g0run lab m01") {
				t.Errorf("m07lab.sh: %v\n%s\ncalls:\n%s\nwant %q in order and the call", err, b, c, want)
			}
			wantM07(t, out, tc.want)
		})
	}
}
