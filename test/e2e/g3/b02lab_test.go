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
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// fakeGo is a go that logs its calls to log and prints as expansion does
// that a probe call has passed through the added relay, once four are
// listed.
func fakeGo(log string) string {
	return "#!/bin/sh\necho \"go $*\" >>" + log + "\n" + `for d; do [ ! -e "$d/probes.tsv" ] || break; done
if [ "$(wc -l <"$d/probes.tsv")" -ge ${B02_FIRST:-4} ]; then echo '{"first": "t"}'; else echo '{}'; fi
[ -e "$d/probes-end" ] # as expansion, 1 while a probe is under way
`
}

// fakeSipcase is a sipcase that logs its arguments to log and makes what
// b02's drivers wait for. It ends the call that runs once its trigger is
// there, or on TERM.
func fakeSipcase(log string) string {
	return "#!/bin/bash\necho \"sipcase $*\" >>" + log + `
while [ $# -gt 0 ]; do [ "$1" != -out ] || d=$2; shift; done
[ "${d##*/}" = call ] || exit 0
trap 'echo "sipcase stopped" >>` + log + `; exit 1' TERM
mkdir -p "$d/triggers" "$d/live/ua-a"
echo run-1 >"$d/run-id"
echo '{"id": "call", "result": "SIP/2.0 200 OK"}' >"$d/live/ua-a/steps.jsonl"
until [ -e "$d/triggers/bye" ]; do /bin/sleep 0.1; done
[ ! -s "$d/until" ] || echo "sipcase ended the call" >>` + log + "\n"
}

// runB02Lab runs b02lab.sh on a fake lab whose relay-3 is Ready if ready
// and then a candidate if candidate, with more in its environment.
func runB02Lab(t *testing.T, ready, candidate bool, more ...string) (out, calls string, err error) {
	t.Helper()
	wait := "exit 0"
	if !ready {
		wait = "exit 1"
	}
	// relay-3's claim is gone once the probes have ended.
	env, log := labfake.Lab(t, `case "$*" in
*"get resourceclaims "*"--watch --output-watch-events"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "relay-1-c", "ownerReferences": [{"name": "relay-1"}]},
    "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}}'
  echo '{"type": "ADDED", "object": {"metadata": {"name": "relay-3-c", "ownerReferences": [{"name": "relay-3"}]}}}'
  echo '{"type": "MODIFIED", "object": {"metadata": {"name": "relay-3-c", "ownerReferences": [{"name": "relay-3"}]},
    "status": {"allocation": {"devices": {"results": [{"device": "b3"}]}}}}}'
  echo '{"type": "DELETED", "object": {"metadata": {"name": "relay-3-c", "ownerReferences": [{"name": "relay-3"}]}}}'
  exec sleep 60 ;;
*"get pods "*"--watch --output-watch-events"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "relay-1", "annotations": {"dra.voip/block": "b1"}}}}'
  echo '{"type": "ADDED", "object": {"metadata": {"name": "relay-3", "annotations": {"dra.voip/block": "b3"}}}}'
  exec sleep 60 ;;
*"--watch --output-watch-events"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "relay-1"}}}'; exec sleep 60 ;;
*"create -f -") cat >/dev/null ;;
*"wait -n voip-ns1 --for=condition=Ready pod/relay-3"*) `+wait+` ;;
*"pod relay-3 -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "`+map[bool]string{true: "True", false: "False"}[ready]+`"}]}}' ;;
*resourceClaimStatuses*) echo claim-3 ;;
*annotations.dra*voip/grant*) echo u3 ;;
*"resourceclaim -o json claim-3") echo '{"metadata": {"uid": "u3"}}' ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u3", "candidate": `+strconv.FormatBool(candidate)+`, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"get endpointownerships -o json") echo '{"items": [{"spec": {"blocks": [{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 20000, "mediaLast": 20255},
  {"name": "b3", "advertisedIP": "10.77.0.11", "mediaFirst": 20256, "mediaLast": 20511}]}}]}' ;;
*) echo '{"items": []}' ;;
esac
`)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	stage := strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "go"):               fakeGo(log),
		filepath.Join(stage, "bin", "sipcase"): fakeSipcase(log),
	})
	out = t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "b02lab.sh"), out)
	cmd.Env = append(os.Environ(), append(env, "B02_BEFORE=2", "B02_PERIOD=1", "B02_AFTER=1", "pod_s=3", "ready_s=4", "candidate_s=2")...)
	cmd.Env = append(append(cmd.Env, labfake.FastSleep(t)), more...)
	b, err := cmd.CombinedOutput()
	t.Logf("b02lab.sh:\n%s", b)
	c, _ := os.ReadFile(log)
	return out, string(c), err
}

// checkPlan wants out/plan.json to be the plan of arm in runB02Lab.
func checkPlan(t *testing.T, out, arm string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "plan.json"))
	var got bytes.Buffer
	if err == nil {
		err = json.Compact(&got, b)
	}
	want := `{"arm":"` + arm + `","relays":2,"blocks":2,"before":2,"period":1,"after":1,` +
		`"deadlines":{"pod":3,"ready":4,"candidate":2,"probing":780,"probes":30},"load":{"calls":1,"probes":1,"probeSeconds":2}}`
	if s := strings.TrimSpace(got.String()); err != nil || s != want {
		t.Errorf("plan.json is %s, %v, want %s", s, err, want)
	}
}

// b02lab.sh places the call and then the probes beside it, adds relay-3
// on worker-a, probes on until one went through it, here once eight are
// listed, and ends the call before it reads the times.
func TestB02Lab(t *testing.T) {
	t.Parallel()
	out, calls, err := runB02Lab(t, true, true, "B02_FIRST=8")
	if err != nil {
		t.Fatalf("b02lab.sh: %v", err)
	}
	probe := "sipcase lab -ssh "
	want := []string{"-out " + out + "/call -limit 30m\n", probe, "-a-ua ua-c -b-ua ua-d", " -beside run-1 -limit 45s\n", "create -f -\n",
		"wait -n voip-ns1 --for=condition=Ready pod/relay-3 --timeout=4s\n", probe, "-a-ua ua-c", "sipcase ended the call\n",
		"go run ./test/e2e/g3/cmd/expansion -media 10.77.0.11:20256-20511 -call call " + out + " relay-3\n"}
	if !labfake.InOrder(calls, want) {
		t.Errorf("b02lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	checkPlan(t, out, "dra")
	script, err := os.ReadFile(filepath.Join(out, "probe-script.json"))
	if want := `[{"id": "call", "action": "invite"}, {"id": "end", "action": "bye", "delay": "2s"}]` + "\n"; err != nil || string(script) != want {
		t.Errorf("probe-script.json is %q, %v, want %q", script, err, want)
	}
	list, err := os.ReadFile(filepath.Join(out, "probes.tsv"))
	if n := strings.Count(calls, "-a-ua ua-c"); err != nil || n < 8 || strings.Count(string(list), "\n") != n {
		t.Errorf("probes.tsv is %q, %v, for %d probe calls, want a line for each and at least 8", list, err, n)
	}
	if b, err := os.ReadFile(filepath.Join(out, "steps.txt")); err != nil || strings.Contains(string(b), "no probe call has passed") {
		t.Errorf("steps.txt is %q, %v, though a probe call went through relay-3", b, err)
	}
	until, err := os.ReadFile(filepath.Join(out, "call", "until"))
	if _, perr := time.Parse(time.RFC3339Nano+"\n", string(until)); err != nil || perr != nil {
		t.Errorf("call/until is %q, %v, want a time", until, err)
	}
	for f, want := range map[string]string{"added-media": "10.77.0.11:20256-20511\n", "call.exit": "0\n", "expansion.json": "{\"first\": \"t\"}\n", "watch-whole": ""} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || string(b) != want {
			t.Errorf("%s is %q, %v; want %q", f, b, err, want)
		}
	}
}

// A relay-3 that got a block and did not come still leaves the evidence
// for the judge, with the time at which the driver gave up.
func TestB02LabNotReady(t *testing.T) {
	t.Parallel()
	out, calls, err := runB02Lab(t, false, false)
	if err != nil {
		t.Fatalf("b02lab.sh: %v", err)
	}
	if want := "cmd/expansion -media 10.77.0.11:20256-20511 -call call " + out + " relay-3\n"; !labfake.InOrder(calls, []string{"sipcase ended the call\n", want}) {
		t.Errorf("b02lab.sh did not end with %q:\n%s", want, calls)
	}
	if n := strings.Count(calls, "cmd/expansion"); n != 1 {
		t.Errorf("b02lab.sh ran expansion %d times, want once, without a wait for a probe through relay-3", n)
	}
	if b, err := os.ReadFile(filepath.Join(out, "added-media")); err != nil || string(b) != "10.77.0.11:20256-20511\n" {
		t.Errorf("added-media is %q, %v", b, err)
	}
	b, err := os.ReadFile(filepath.Join(out, "gave-up"))
	if _, perr := time.Parse(time.RFC3339Nano+"\n", string(b)); err != nil || perr != nil {
		t.Errorf("gave-up is %q, %v, want a time", b, err)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); err != nil {
		t.Error(err)
	}
}

// Without a probe call through relay-3 the driver places B02_PROBES more
// once relay-3 is up, or probes for B02_LIMIT seconds, and still leaves the
// evidence.
func TestB02LabNoneThrough(t *testing.T) {
	t.Parallel()
	for _, limit := range []string{"B02_PROBES=12", "B02_LIMIT=8"} {
		out, calls, err := runB02Lab(t, true, true, "B02_FIRST=99", "B02_BEFORE=6", limit)
		if err != nil {
			t.Fatalf("b02lab.sh with %s: %v", limit, err)
		}
		up, err := os.Stat(filepath.Join(out, "added-media"))
		if err != nil {
			t.Fatal(err)
		}
		list, err := os.ReadFile(filepath.Join(out, "probes.tsv"))
		n := 0 // since relay-3 is up
		for l := range strings.Lines(string(list)) {
			_, start, _ := strings.Cut(strings.TrimSpace(l), "\t")
			if at, err := time.Parse(time.RFC3339Nano, start); err != nil {
				t.Error(err)
			} else if at.After(up.ModTime()) {
				n++
			}
		}
		if err != nil || limit == "B02_PROBES=12" && n < 12 || n >= 30 {
			t.Errorf("b02lab.sh with %s placed %d probe calls once relay-3 was up, %v:\n%s", limit, n, err, calls)
		}
		if b, err := os.ReadFile(filepath.Join(out, "steps.txt")); err != nil || !strings.Contains(string(b), "no probe call has passed through the added relay") {
			t.Errorf("steps.txt with %s is %q, %v, want it to say that none passed", limit, b, err)
		}
		if b, err := os.ReadFile(filepath.Join(out, "expansion.json")); err != nil || string(b) != "{}\n" {
			t.Errorf("expansion.json with %s is %q, %v", limit, b, err)
		}
	}
}

// The limits that callslib.sh has by default give the judge enough probe
// calls to fail a run.
func TestB02LabLimits(t *testing.T) {
	b, err := os.ReadFile("callslib.sh")
	if err != nil {
		t.Fatal(err)
	}
	for name, least := range map[string]int{"B02_PROBES": b02Probes, "B02_LIMIT": int(b02Probing.Seconds())} {
		m := regexp.MustCompile(`\$\{` + name + `:-(\d+)\}`).FindSubmatch(b)
		if m == nil {
			t.Errorf("callslib.sh has no default for %s", name)
		} else if n, err := strconv.Atoi(string(m[1])); err != nil || n < least {
			t.Errorf("%s is %s by default, want at least %d", name, m[1], least)
		}
	}
}

// The probes go on for B02_AFTER once relay-3 is Ready, though it is no
// candidate, and the judge gets where it takes media.
func TestB02LabNoCandidate(t *testing.T) {
	out, calls, err := runB02Lab(t, true, false, "B02_AFTER=10")
	if err != nil {
		t.Fatalf("b02lab.sh: %v", err)
	}
	probe := "-a-ua ua-c -b-ua ua-d"
	if want := []string{"get -n voip-ns1 pod relay-3 -o json\n", probe, probe, probe, "sipcase ended the call\n", " -media 10.77.0.11:20256-20511 "}; !labfake.InOrder(calls, want) {
		t.Errorf("b02lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "gave-up")); !os.IsNotExist(err) {
		t.Errorf("gave-up: %v, want no such file", err)
	}
}

// With B01_ARM=baseline the driver takes relay-3's grant and block from its
// Pod and asks for no claim.
func TestB01LabBaseline(t *testing.T) {
	t.Parallel()
	out, calls, err := runB02Lab(t, true, true, "B01_ARM=baseline")
	if err != nil {
		t.Fatalf("b02lab.sh: %v", err)
	}
	if want := "cmd/expansion -baseline -media 10.77.0.11:20256-20511 -call call " + out + " relay-3\n"; !strings.Contains(calls, want) || strings.Contains(calls, "resourceclaim") {
		t.Errorf("b02lab.sh's calls lack %q or read a claim:\n%s", want, calls)
	}
	checkPlan(t, out, "baseline")
	if _, _, err := runB02Lab(t, true, true, "B01_ARM=other"); err == nil {
		t.Error("b02lab.sh ran the arm other")
	}
}
