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
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// runX02Lab runs x02lab.sh against a fake lab with fakeFiles in FAKE.
// FAKE/calls has the calls that relay-1 holds ports for, FAKE/ended is
// there once they got their delete: from the fourth look at the sockets
// on, their ports are free. FAKE/uas-ended is there when SIPp's UAS on
// ua-2 has ended, and FAKE/unread when step 50's calls failed and what
// the driver reads after them cannot be read. The fake g0run ends when the driver has seen all calls
// of its step.
func runX02Lab(t *testing.T, fakeFiles ...string) (out, calls string, err error) {
	t.Helper()
	fake := t.TempDir()
	for _, f := range fakeFiles {
		labfake.WriteFiles(t, map[string]string{filepath.Join(fake, f): ""})
	}
	env, log := labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true}, "status": {"readBack": "Matched"}}]}' ;;
*"get endpointownerships"*) echo '{"items": [{"spec": {"blocks": [{"mediaFirst": 20000, "mediaLast": 20255}]}}]}' ;;
*"logs -n voip-ns1 relay-1 -c relay"*)
  [ ! -e `+fake+`/unread ] || [ ! -e `+fake+`/ended ] || [ "$(cat `+fake+`/load)" != 48 ] || exit 1
  for i in $(seq "$(cat `+fake+`/calls)"); do
    echo "[1.0] INFO: [c$i@a/z9]: [control] Received command 'offer' from 127.0.0.1:1"
    [ ! -e `+fake+`/ended ] || echo "[2.0] INFO: [c$i@a]: [control] Received command 'delete' from 127.0.0.1:1"
  done ;;
*) echo '{}' ;;
esac
`)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(fake, "calls"): "0\n",
		// The date of uutils prints 45 ms as .450 for %3N.
		filepath.Join(bin, "date"): `#!/bin/sh
case "$*" in *%3N*) echo 2026-12-25T10:00:01.450Z ;; *) echo 2026-12-25T10:00:01.045000716 ;; esac
`,
		filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + log + `
cd ` + fake + `
case "$1" in
*"podman load"*) echo aa11 ;;
*State.Running*) [ ! -e uas-ended ] && echo true || echo false ;;
*"--name dravoip-load-uac-"*) [ "$(cat calls)" = 0 ] || echo "old ports" >>` + log + `
  n=${1#*uac-}; echo $((${n%% *} - 2)) >load; cp load calls; rm -f ended ;;
*"podman wait"*) cp load calls; touch ended; if [ -e unread ] && [ "$(cat load)" = 48 ]; then echo 1; else echo 0; fi ;;
*stat-*) [ ! -e unread ] || [ ! -e ended ] || [ "$(cat load)" != 48 ] || exit 1
  echo "CurrentCall;SuccessfulCall(C)"; if [ -e ended ]; then echo "0;$(cat load)"; else echo "$(cat load);0"; fi ;;
*rtt-*) [ ! -e unread ] || [ "$(cat load)" != 48 ] || exit 1
  echo "call;window_ms;sent;matched;avg_ms;max_ms;duplicates;late;missing;tag"
  for i in $(seq "$(cat load)"); do echo "$i;0;50;50;1.0;2.0;0;0;0;1"; done ;;
*"ss -uanH"*) [ ! -e ended ] || { echo look >>ended; [ "$(wc -l <ended)" -lt 4 ] || echo 0 >calls; }
  echo "UNCONN 0 0 10.77.0.11:25001 0.0.0.0:*"
  for i in $(seq $((4 * $(cat calls)))); do echo "UNCONN 0 0 10.77.0.11:$((19999 + i)) 0.0.0.0:*"; done ;;
esac
`,
		filepath.Join(stage, "bin", "g0run"): `#!/bin/sh
echo "g0run $*" >>` + log + `
[ "$1" = lab ] || exit 0
while [ $# -gt 1 ]; do [ "$1" = -out ] && o=$2; shift; done
n=${o##*step-}
echo "$n" >` + fake + `/calls
[ "$n" != 1 ] || rm -f ` + fake + `/ended
i=0
until grep -q "\"step\":$n,\"sessions\":$n," "${o%/*}/looks.jsonl" || [ $i = 100 ]; do i=$((i + 1)); sleep 0.1; done
[ "$n" != 1 ] || touch ` + fake + `/ended
`,
		filepath.Join(stage, "sipp", "sipp.json"):            `{"image": "localhost/dra-voip/sipp:v1", "imageID": "aa11"}`,
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"runID": "g3-x02"}`,
	})
	out = t.TempDir()
	cmd := exec.Command("./x02lab.sh", out)
	cmd.Env = append(append(os.Environ(), env...), labfake.FastSleep(t))
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(log)
	return out, string(c), err
}

func TestX02Lab(t *testing.T) {
	t.Parallel()
	out, calls, err := runX02Lab(t)
	want := []string{"ssh dravoip@10.78.0.21 sudo podman load", "ssh dravoip@10.78.0.22 sudo podman load",
		"ssh dravoip@10.78.0.22 sudo podman run -d --name dravoip-load-uas", "create -f -", "g0run lab variant -case M01 -purpose check",
		"ssh dravoip@10.78.0.21 sudo podman run -d --name dravoip-load-uac-10 ", "-m 8 -l 8 ", "g0run lab variant -case crosstalk -variant same-relay -purpose check",
		"dravoip-load-uac-50 ", "-m 48 -l 48 ", "g0run lab variant -case crosstalk", "g0run judge -dir " + out + "/step-50 "}
	if err != nil || !labfake.InOrder(calls, want) || strings.Contains(calls, "old ports") {
		t.Fatalf("x02lab.sh: %v\ncalls:\n%s\nwant %q in order", err, calls, want)
	}
	if looks, _ := os.ReadFile(filepath.Join(out, "looks.jsonl")); !strings.Contains(string(looks), `"at":"2026-12-25T10:00:01.045Z"`) {
		t.Errorf("looks.jsonl has not the time of the date of 45 ms after the second:\n%s", looks)
	}
	// Each oracle call runs and is judged with the approved oracle of the lab.
	args := strings.Fields(calls)
	var files []string
	for i, a := range args {
		if a == "-oracle" {
			files = append(files, args[i+1])
		}
	}
	if len(files) != 6 {
		t.Fatalf("g0run got oracles %q, want 6", files)
	}
	for _, f := range files {
		p, _, err := oracle.LoadApproved(f)
		if err == nil {
			_, err = p.Batch("g0b")
		}
		if err != nil {
			t.Errorf("x02lab.sh's oracle: %v", err)
		}
	}
	obs, err := X02(out)
	if err != nil || len(obs) != 4 {
		t.Fatalf("X02() of x02lab.sh's run = %+v, %v", obs, err)
	}
	for _, o := range obs {
		if o.Result != "holds" {
			t.Errorf("X02() of x02lab.sh's run: %+v, want it to hold", o)
		}
	}
	// 48 of the 50 calls are SIPp's, which hold their ports after the end.
	var s struct {
		Derived struct{ During, After map[string]float64 }
	}
	if err := readJSON(filepath.Join(out, "step-50.json"), &s); err != nil || s.Derived.During["callsInDeleteDelay"] != 0 ||
		s.Derived.During["freePortPairs"] != 28 || s.Derived.After["callsInDeleteDelay"] != 48 || s.Derived.After["freePortPairs"] != 32 {
		t.Errorf("step-50.json derives %+v (%v), want 0 calls in delete delay and 28 free pairs, then 48 and 32", s.Derived, err)
	}
}

// A failed call fails X02 also when the reads after it failed.
func TestX02LabUnread(t *testing.T) {
	t.Parallel()
	out, _, err := runX02Lab(t, "unread")
	if err != nil {
		t.Fatal(err)
	}
	obs, err := X02(out)
	want := []string{"holds", "holds", "fail", "holds"}
	for i, o := range obs {
		if string(o.Result) != want[i] {
			t.Errorf("X02() = %+v (%v), want %s", o, err, want[i])
		}
	}
}

// A run whose UAS on ua-2 has ended stops before it records a step.
func TestX02LabUASEnded(t *testing.T) {
	t.Parallel()
	out, _, err := runX02Lab(t, "uas-ended")
	if _, serr := os.Stat(filepath.Join(out, "step-10.json")); err == nil || serr == nil {
		t.Errorf("x02lab.sh without a UAS: %v, step-10.json: %v; want both to fail", err, serr)
	}
}
