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

package gatefault

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// labStubs are the lab's commands for gatefault-lab.sh: ssh runs the
// VM's command here, in a child that a stop of ssh does not reach, as a
// stop of the real ssh does not reach the VM; ctr lists the faults image.
var labStubs = map[string]string{
	"ssh":     "#!/bin/bash\nwhile [[ $1 != -- ]]; do shift; done\nshift\nif [[ $1 == 'sudo bash -s' ]]; then bash -s <&0 & else bash -c \"$1\" & fi\nwait $!\n",
	"ctr":     "#!/bin/sh\necho 'REF TYPE DIGEST SIZE'\necho \"$CTR_IMAGE application/vnd.oci.image.manifest.v1+json sha256:d1 10\"\n",
	"kubectl": "#!/bin/sh\nexit 0\n",
	"tcpdump": stubs["tcpdump"],
}

// labRun runs script after sourcing gatefault-lab.sh for case M16 with
// OUT_DIR out, a stage and a lab state of its own, and the stubs. It
// returns the output and the stage.
func labRun(t *testing.T, out, script string, env ...string) (string, string, error) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin, stage, state := t.TempDir(), t.TempDir(), t.TempDir()
	files := map[string]string{
		filepath.Join(stage, "images.env"):               "RELAY=localhost/dra-voip/voip-relay:c\nRELAY_FAULTS=localhost/dra-voip/voip-relay-faults:c\n",
		filepath.Join(stage, "relay-faults/voip-relay"):  "binary",
		filepath.Join(stage, "relay-faults/sbom.txt"):    "sbom",
		filepath.Join(stage, "commit"):                   "c0ffee\n",
		filepath.Join(stage, "gatefault-hold.sh"):        "the stage's helper",
		filepath.Join(stage, "bin/path"):                 "#!/bin/sh\necho \"$@\" >\"$OUT_ARGS\"\n[ -z \"$PATH_SLEEP\" ] || exec sleep \"$PATH_SLEEP\"\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(state, "builds/b1/ssh/id_ed25519"): "",
	}
	for name, s := range labStubs {
		files[filepath.Join(bin, name)] = s
	}
	for name, s := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", `source "$1/test/e2e/g2/gatefault-lab.sh" "$2"
`+script, "lab", repo, out)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "STAGE="+stage, "LAB_STATE="+state, "GATEFAULT_CASE=M16",
		"CTR_IMAGE=localhost/dra-voip/voip-relay-faults:c", "OUT_ARGS="+filepath.Join(out, "args"))
	cmd.Env = append(cmd.Env, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // as the runner does
	b, err := cmd.CombinedOutput()
	return string(b), stage, err
}

// lab_r takes the image's files and the commit from the stage, and the
// digest worker-a's containerd lists for RELAY_FAULTS.
func TestLabR(t *testing.T) {
	out := t.TempDir()
	if b, _, err := labRun(t, out, "mkdir -p \"$out/image\"\nlab_r\necho \"$helper\""); err != nil || !strings.Contains(b, "the stage's helper") {
		t.Fatalf("lab_r = %v, want the stage's helper:\n%s", err, b)
	}
	for name, want := range map[string]string{"image/digest": "sha256:d1\n", "image/voip-relay": "binary", "image/sbom.txt": "sbom", "commit": "c0ffee\n"} {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
	b, _, err := labRun(t, t.TempDir(), "mkdir -p \"$out/image\"\nlab_r", "CTR_IMAGE=localhost/dra-voip/voip-relay:c")
	if err == nil || !strings.Contains(b, "worker-a has no image localhost/dra-voip/voip-relay-faults:c") {
		t.Errorf("lab_r without the image = %v, want its fail:\n%s", err, b)
	}
}

// X is sipcase lab's call in NG11's early variant alone, with the scripts
// of the kind driver.
func TestLabNG11Call(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for variant, want := range map[string]string{
		"early": "sipcase lab -ssh BUILD/ssh -sipua STAGE/bin/sipua -limit 25s -a " + repo + "/test/e2e/g2/../../media/sipua/testdata/ng11-early-ua-a.json -b " +
			repo + "/test/e2e/g2/../../media/sipua/testdata/ng11-early-ua-b.json -out OUT/x-1\n",
		"delete-delay": "path lab-call -ssh BUILD/ssh -duration 10s -out OUT/x-1\n",
		"tombstone":    "path lab-call -ssh BUILD/ssh -duration 10s -out OUT/x-1\n",
	} {
		out := t.TempDir()
		// $build is below the lab state.
		b, stage, err := labRun(t, out, `for c in path sipcase; do
  printf '#!/bin/sh\necho %s "$@"\n' "$c" >"$STAGE/bin/$c"
  chmod +x "$STAGE/bin/$c"
done
x_start 1
wait "${placing[0]}"
echo "$build"`, "GATEFAULT_CASE=NG11", "GATEFAULT_VARIANT="+variant)
		if err != nil {
			t.Fatalf("%s: x_start = %v:\n%s", variant, err, b)
		}
		want = strings.NewReplacer("BUILD", strings.TrimSpace(b), "STAGE", stage, "OUT", out).Replace(want)
		if got, err := os.ReadFile(filepath.Join(out, "x-1.log")); err != nil || string(got) != want {
			t.Errorf("%s placed\n%s%v; want\n%s", variant, got, err, want)
		}
	}
}

// In a formal run, and in a check that asks for it, X is one formal run of
// g0run under netem with an approved oracle, for which the hold helper
// waits longer. X of NG11's early variant is never answered and has none.
func TestLabFormalCall(t *testing.T) {
	formal := []string{"G3_PURPOSE=formal", "G3_SERIES=2", "G3_ATTEMPT=3", "G3_SEED=5"}
	const path, kind = "path lab-call -ssh", " 8 300"
	for _, tc := range []struct {
		name, want, waits string
		env               []string
	}{
		{"M16", "-case M16 -purpose formal", " 1 900", formal},
		{"NG05", "-case NG05 -purpose formal", " 1 900", formal},
		{"M17", "-variant replaced -state", " 1 900", formal},
		{"M16", "-case M16 -purpose formal", " 1 900", append([]string{"GATEFAULT_NETEM=1", "G3_PURPOSE=check"}, formal[1:]...)},
		{"M16", path, kind, append([]string{"G3_PURPOSE=check"}, formal[1:]...)},
		{"M11", "-case M11 -purpose formal", " 1 900", formal},
		{"NG11", "-variant delete-delay -state", " 1 900", append([]string{"GATEFAULT_VARIANT=delete-delay"}, formal...)},
		{"NG11", "-variant tombstone -state", " 1 900", append([]string{"GATEFAULT_VARIANT=tombstone"}, formal...)},
		{"NG11", "sipcase lab -ssh", kind, append([]string{"GATEFAULT_VARIANT=early"}, formal...)},
	} {
		out := filepath.Join(t.TempDir(), "run")
		if err := os.Mkdir(out, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _, err := labRun(t, out, `echo '{"runID": "g3-run"}' >"$build/needs-revert"
for c in path g0run sipcase; do
  printf '#!/bin/sh\necho %s "$@"\necho %s >>%s/started\nsleep 0.3\ntouch %s/x-ready.wait\n' "$c" "$c" "$out" "$out" >"$STAGE/bin/$c"
  chmod +x "$STAGE/bin/$c"
done
x_ahead
[[ ! -e $out/x-ready && (${#placing[@]} == 0 || -e $out/x-ready.wait) ]] || exit 1
x_start 1
[[ $GATEFAULT_CASE != M11 || -e $out/x-ready ]] || exit 1
wait "${placing[0]}"
[[ $(wc -l <"$out/started") == 1 ]] || exit 1
echo "$x_tries $hit_limit"`, append(tc.env, "GATEFAULT_CASE="+tc.name)...)
		if err != nil || !strings.HasSuffix(" "+strings.TrimSpace(b), tc.waits) {
			t.Errorf("%s %q: x_start = %v, want the waits%s:\n%s", tc.name, tc.env, err, tc.waits, b)
		}
		got, err := os.ReadFile(filepath.Join(out, "x-1.log"))
		want := []string{tc.want}
		if tc.waits != kind {
			want = append(want, "g0run lab variant ", " -plan "+filepath.Dir(out)+"/plan.json -seed 5 -series 2 -attempt 3 -netem-delay-ms 150 -netem-jitter-ms 70",
				"-out "+out+"/x-1 -lock-fd 3 -g2 "+out+" -g2-mark g3-run -duration 20s")
		}
		for _, w := range want {
			if err != nil || !strings.Contains(string(got), w) {
				t.Errorf("%s %q placed\n%s%v; want %q", tc.name, tc.env, got, err, w)
			}
		}
		if tc.waits != kind {
			_, args, _ := strings.Cut(string(got), " -oracle ")
			file, _, _ := strings.Cut(args, " ")
			if _, _, err := oracle.LoadApproved(file); err != nil {
				t.Errorf("%s %q: g0run got -oracle %q: %v", tc.name, tc.env, file, err)
			}
		}
	}
	if b, _, err := labRun(t, t.TempDir(), "echo sourced", "G3_PURPOSE=formal"); err == nil || !strings.Contains(b, "G3_SEED") {
		t.Errorf("a formal run without the runner's G3_SEED = %v, want an error:\n%s", err, b)
	}
}

// A driver that ends early, by itself or when the runner stops its process
// group, waits until g0run took down its run, or kills it when that takes
// too long.
func TestLabFormalCallStopped(t *testing.T) {
	const slow, never = "trap 'sleep 2; touch g0run.stopped; exit' TERM", "trap '' TERM"
	for _, tc := range []struct{ name, start, trap, end string }{
		{"M16", "x_start 1", slow, `fail "an early way out"`},
		{"M16", "x_start 1", slow, "kill -- -$$; sleep 10"},
		{"M16", "x_start 1", slow, `(sleep 1; kill $$) & fail "an early way out"`},
		{"M16", "x_start 1", never, `group_limit=1; fail "an early way out"`},
		{"M10", "g2_relay() { :; }; echo 'Confirmed peer address' >\"$out/relay-R.log\"; a_start", slow, `fail "an early way out"`},
		{"M11", `: >"$out/x-ready.wait"; x_ahead`, slow, `fail "an early way out"`},
	} {
		out := filepath.Join(t.TempDir(), "run")
		if err := os.Mkdir(out, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _, err := labRun(t, out, `echo '{"runID": "g3-run"}' >"$build/needs-revert"
printf '#!/bin/bash\ncd %q\n%s\necho $$ >g0run.pid\nfor _ in {1..600}; do sleep 0.1; done\n' "$out" "$G0RUN_TRAP" >"$STAGE/bin/g0run"
chmod +x "$STAGE/bin/g0run"
lab_logs() { :; }
trap drv_exit EXIT
`+tc.start+`
await 10 "g0run" test -s "$out/g0run.pid"
`+tc.end, "GATEFAULT_CASE="+tc.name, "GATEFAULT_VARIANT=planned", "G0RUN_TRAP="+tc.trap, "G3_PURPOSE=formal", "G3_SERIES=2", "G3_ATTEMPT=3", "G3_SEED=5")
		if err == nil {
			t.Errorf("%s, %s: the driver passed:\n%s", tc.name, tc.end, b)
		}
		p, err := os.ReadFile(filepath.Join(out, "g0run.pid"))
		if err != nil {
			t.Fatalf("%s, %s: %v:\n%s", tc.name, tc.end, err, b)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(p)))
		if err != nil {
			t.Fatal(err)
		}
		// SIGKILL ends it a little after the driver.
		if !proctest.Exited(pid) && (tc.trap == slow || !exitsWithin(pid, 5*time.Second)) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("%s, %s: g0run runs after the driver:\n%s", tc.name, tc.end, b)
		}
		if _, err := os.Stat(filepath.Join(out, "g0run.stopped")); (err == nil) != (tc.trap == slow) {
			t.Errorf("%s, %s: g0run's own end: %v:\n%s", tc.name, tc.end, err, b)
		}
	}
}

// The driver ends a call that has no process group of its own by its PID.
func TestLabCheckCallStopped(t *testing.T) {
	out := t.TempDir()
	start := time.Now()
	b, _, err := labRun(t, out, `lab_logs() { :; }
trap drv_exit EXIT
x_start 1
echo "${placing[0]}" >"$out/x.pid"
await 10 "path" test -s "$OUT_ARGS"
fail "an early way out"`, "PATH_SLEEP=60")
	if err == nil || time.Since(start) > 30*time.Second {
		t.Errorf("driver = %v after %s, want its fail at once:\n%s", err, time.Since(start), b)
	}
	p, err := os.ReadFile(filepath.Join(out, "x.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(p)))
	if err != nil {
		t.Fatal(err)
	}
	if !proctest.Exited(pid) {
		t.Errorf("path lab-call runs after the driver:\n%s", b)
	}
}

// M17's before-child variant starts R as relay-3 beside relay-1: armed
// and held before RTPengine, with the journal directories listed before R
// is added, or in its control run as it is and Ready.
func TestLabBeforeChild(t *testing.T) {
	script := `leaks() { :; }
gatefault() { echo "gatefault $*" >>"$out/calls"; }
node_sh() { case $2 in *ctr*) echo sha256:d1 ;; *journal*) echo "list" >>"$out/calls"; echo u1 u2 ;; esac; }
arm_new() { echo "$1" >"$out/old"; echo "# pid 1 1"; echo u9; }
claim() { echo '{"metadata": {"uid": "u9"}}'; }
add_relay() { echo "add_relay $*" >>"$out/calls"; }
r_sh() { echo "r_sh $uid $1" >>"$out/calls"; }
kc() { echo "kc $*" >>"$out/calls"; }
mkdir -p "$out/image"
lab_r`
	const add = "add_relay voip-ns1 relay-3 worker-a\n"
	for arm, want := range map[string]string{
		"1": "gatefault faults M17/before-child\nlist\n" + add + `r_sh u9 grep -qx "relay/before-child pause" $d/fault-hits.log` + "\n",
		"0": add + "kc wait -n voip-ns1 --for=condition=Ready pod/relay-3 --timeout=300s\n",
	} {
		out := t.TempDir()
		if b, _, err := labRun(t, out, script, "GATEFAULT_CASE=M17", "GATEFAULT_VARIANT=before-child", "GATEFAULT_ARM="+arm); err != nil {
			t.Fatalf("GATEFAULT_ARM=%s: lab_r = %v:\n%s", arm, err, b)
		}
		if b, err := os.ReadFile(filepath.Join(out, "calls")); err != nil || string(b) != want {
			t.Errorf("GATEFAULT_ARM=%s: calls\n%s%v; want\n%s", arm, b, err, want)
		}
		if b, err := os.ReadFile(filepath.Join(out, "old")); arm == "1" && (err != nil || string(b) != "u1 u2\n") {
			t.Errorf("arm_new got the old directories %q, %v; want u1 u2", b, err)
		}
	}
}

// X is path lab-call's call of 10 s, as on kind, with the lab build's ssh
// files; M10's X is call B, beside call A.
func TestLabXStart(t *testing.T) {
	for _, tc := range []struct {
		env  []string
		call string
	}{
		{nil, "-duration 10s "},
		{[]string{"GATEFAULT_CASE=M10", "GATEFAULT_VARIANT=planned"}, "-call new -duration 10s "},
	} {
		out := t.TempDir()
		if b, _, err := labRun(t, out, "x_start 3\nwait \"${placing[0]}\"", tc.env...); err != nil {
			t.Fatalf("%v: x_start = %v:\n%s", tc.env, err, b)
		}
		b, err := os.ReadFile(filepath.Join(out, "args"))
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(b))
		if len(f) < 3 || f[0] != "lab-call" || f[1] != "-ssh" || !strings.HasSuffix(f[2], "/builds/b1/ssh") ||
			strings.Join(f[3:], " ") != tc.call+"-out "+filepath.Join(out, "x-3") {
			t.Errorf("%v: path %q, want lab-call -ssh BUILD/ssh %s-out OUT_DIR/x-3", tc.env, b, tc.call)
		}
	}
}

// M10 places call A with lab-call, adds relay-2 on worker-b once R
// carries A, and drains R, relay-1, by a RelayDrain or by deleting it.
func TestLabM10(t *testing.T) {
	out := t.TempDir()
	script := `g2_relay() { echo "g2_relay $*" >>"$out/calls"; }
kc() {
  echo "kc $*" >>"$out/calls"
  case $1 in
  create) cat >"$out/created.json" ;;
  get) echo u1 ;;
  auth) echo alice ;;
  esac
}
echo 'Confirmed peer address' >"$out/relay-R.log"
a_start
wait "$placing_a"
r2_add
r_drain
GATEFAULT_VARIANT=sigterm m10_drain`
	if b, _, err := labRun(t, out, script, "GATEFAULT_CASE=M10", "GATEFAULT_VARIANT=planned"); err != nil {
		t.Fatalf("M10 steps = %v:\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "args"))
	if err != nil {
		t.Fatal(err)
	}
	if f := strings.Fields(string(b)); len(f) != 7 || f[0] != "lab-call" || strings.Join(f[3:], " ") != "-call active -out "+filepath.Join(out, "call-a") {
		t.Errorf("call A: path %q, want lab-call -ssh BUILD/ssh -call active -out OUT_DIR/call-a", b)
	}
	calls, err := os.ReadFile(filepath.Join(out, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"g2_relay voip-ns2 relay-2 worker-b\n", "kc create -f -\n", "kc delete -n voip-ns1 pod relay-1 --wait=false\n"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("calls %q, want %q", calls, want)
		}
	}
	created, err := os.ReadFile(filepath.Join(out, "created.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind": "RelayDrain"`, `"namespace": "voip-ns1"`, `"name": "relay-1"`, `"uid": "u1"`, `"requester": "alice"`} {
		if !strings.Contains(string(created), want) {
			t.Errorf("created %s, want %s in the RelayDrain of voip-ns1/relay-1", created, want)
		}
	}
}

// In a formal run one run of g0run has both calls of M10: relay-2 is there
// before it starts, and X waits for x-ready.
func TestLabM10Formal(t *testing.T) {
	out := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _, err := labRun(t, out, `echo '{"runID": "g3-run"}' >"$build/needs-revert"
g2_relay() { echo "g2_relay $*" >>"$out/calls"; }
cat >"$STAGE/bin/g0run" <<'EOF'
#!/bin/sh
echo g0run "$@" | tee -a "$OUT_CALLS"
echo 'Confirmed peer address' >"$(dirname "$OUT_CALLS")/relay-R.log"
EOF
chmod +x "$STAGE/bin/g0run"
export OUT_CALLS=$out/calls
: >"$out/relay-R.log"
a_start
r2_add
[[ ! -e $out/x-ready ]] || echo "X started with A"
x_start 1
[[ -e $out/x-ready && ${placing[0]} == "$placing_a" && $x_tries == 1 ]] || echo "X is not in A's run"
wait "$placing_a"`, "GATEFAULT_CASE=M10", "GATEFAULT_VARIANT=sigterm", "G3_PURPOSE=formal", "G3_SERIES=2", "G3_ATTEMPT=3", "G3_SEED=5")
	if err != nil || strings.Contains(b, "X ") {
		t.Fatalf("M10's calls = %v:\n%s", err, b)
	}
	calls, err := os.ReadFile(filepath.Join(out, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	relay, run, ok := strings.Cut(string(calls), "\n")
	if !ok || relay != "g2_relay voip-ns2 relay-2 worker-b" || strings.Count(run, "\n") != 1 {
		t.Errorf("calls %q, want relay-2 once and then one g0run", calls)
	}
	for _, want := range []string{"-case M10 -purpose formal", "-variant sigterm -ready " + out + "/x-ready", "-out " + out + "/call-a ", "-duration 60s"} {
		if !strings.Contains(run, want) {
			t.Errorf("g0run %q, want %q", run, want)
		}
	}
}

// X of a formal planned run starts 6.9 s before a round of R's node, the
// last of which wrote a heartbeat. A relay whose Pod is deleted drains at once.
func TestLabM10Round(t *testing.T) {
	formal := []string{"GATEFAULT_CASE=M10", "G3_PURPOSE=formal", "G3_SERIES=2", "G3_ATTEMPT=3", "G3_SEED=5"}
	for _, tc := range []struct{ variant, now, want string }{
		{"planned", "1000000002000000000", "sleep 1.100000000\n"},
		{"planned", "1000000003200000000", "sleep 4.900000000\n"},
		{"sigterm", "1000000002000000000", ""},
	} {
		out := t.TempDir()
		b, _, err := labRun(t, out, `node_log() {
  echo 'dravoip-event {"realtime":999999990000000000,"kind":"external-lock","data":{"heldNs":1,"holder":"heartbeat","waitNs":0}}'
  echo 'dravoip-event {"realtime":1000000000000000000,"kind":"external-lock","data":{"heldNs":1,"holder":"heartbeat","waitNs":0}}'
  echo 'dravoip-event {"realtime":1000000000700000000,"kind":"external-lock","data":{"heldNs":1,"holder":"SyncTightenings","waitNs":0}}'
  echo 'dravoip-event {"realtime":1000000001000000000,"kind":"unprepare"}'
}
date() { echo "$NOW"; }
sleep() { [[ ! -e $out/x-ready ]] && echo "sleep $1"; }
placing_a=1
x_start 1
[[ -e $out/x-ready ]]`, append(formal, "GATEFAULT_VARIANT="+tc.variant, "NOW="+tc.now)...)
		if err != nil || b != tc.want {
			t.Errorf("X of %s at %s: %v, printed %q, want %q", tc.variant, tc.now, err, b, tc.want)
		}
	}
	b, _, err := labRun(t, t.TempDir(), "node_log() { :; }\nplacing_a=1\nx_start 1", append(formal, "GATEFAULT_VARIANT=planned")...)
	if err == nil || !strings.Contains(b, "worker-a's node logged no heartbeat") {
		t.Errorf("X without a round in the node's log: %v, want its fail:\n%s", err, b)
	}
}

// The driver of a formal run waits for M10's media of call A, and for M11's
// g0run to be ready, until hit_limit, and no longer than g0run runs.
func TestLabFormalCallWait(t *testing.T) {
	for _, tc := range []struct{ name, start, g0run, limit, want string }{
		{"M10", "a_start", "exit 1", "15", "g0run ended without relay-1's media of call A"},
		{"M10", "a_start", "exec sleep 30", "1", "no relay-1's media of call A within 1 s"},
		{"M11", "x_ahead", "exit 1", "15", "g0run ended without x-ready.wait"},
	} {
		out := filepath.Join(t.TempDir(), "run")
		if err := os.Mkdir(out, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _, err := labRun(t, out, `echo '{"runID": "g3-run"}' >"$build/needs-revert"
g2_relay() { :; }
printf '#!/bin/sh\n%s\n' "$G0RUN" >"$STAGE/bin/g0run"
chmod +x "$STAGE/bin/g0run"
: >"$out/relay-R.log"
trap calls_stop EXIT
hit_limit=$LIMIT
`+tc.start, "GATEFAULT_CASE="+tc.name, "GATEFAULT_VARIANT=planned", "G3_PURPOSE=formal", "G3_SERIES=2", "G3_ATTEMPT=3", "G3_SEED=5", "G0RUN="+tc.g0run, "LIMIT="+tc.limit)
		if err == nil || !strings.Contains(b, tc.want) {
			t.Errorf("%s %s: %s = %v, want %q:\n%s", tc.name, tc.g0run, tc.start, err, tc.want, b)
		}
	}
}

// A lab run that fails after starting a capture stops tcpdump on R's VM
// by its PID file there. Its filter reaches tcpdump in one piece.
func TestLabCaptureStoppedOnExit(t *testing.T) {
	out := t.TempDir()
	script := `trap drv_exit EXIT
pid_dir=$out
capture c.txt lo -A "udp port 1 or (udp and ip[6:2] & 0x1fff != 0)"
cp "$out/capture-c.txt.pid" "$out/tcpdump.pid"
fail "an early way out"`
	if b, _, err := labRun(t, out, script); err == nil || !strings.Contains(b, "an early way out") {
		t.Fatalf("driver = %v, want the fail:\n%s", err, b)
	}
	if b, err := os.ReadFile(filepath.Join(out, "c.txt.stderr")); !strings.Contains(string(b), "\ntcpdump: 0 packets captured, 2 packets received") {
		t.Errorf("tcpdump printed %q, %v; want its first counts", b, err)
	}
	b, err := os.ReadFile(filepath.Join(out, "tcpdump.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
	defer tick.Stop()
	for !proctest.Exited(pid) {
		select {
		case <-deadline:
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("tcpdump %d still runs after the driver exited", pid)
		case <-tick.C:
		}
	}
	if _, err := os.Stat(filepath.Join(out, "capture-c.txt.pid")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the PID file on R's VM: %v, want it removed", err)
	}
}

// The lab's add_relay asks for the relay on its node and keeps the Relay
// in OUT_DIR/relays, as demo.sh's does on kind.
func TestLabAddRelay(t *testing.T) {
	out := t.TempDir()
	script := `kubectl() {
  case " $* " in
  *" create "*) cat >"$out/created.json" ;;
  *" get -n voip-ns1 relay relay-4 "*) echo '{"kind": "Relay"}' ;;
  esac
}
add_relay voip-ns1 relay-4 worker-a`
	if b, _, err := labRun(t, out, script); err != nil {
		t.Fatalf("add_relay = %v:\n%s", err, b)
	}
	var r struct {
		Metadata struct{ Name, Namespace string }
		Spec     struct{ NodeNames []string }
	}
	if b, err := os.ReadFile(filepath.Join(out, "created.json")); err != nil || json.Unmarshal(b, &r) != nil ||
		r.Metadata.Name != "relay-4" || r.Metadata.Namespace != "voip-ns1" || !slices.Equal(r.Spec.NodeNames, []string{"worker-a"}) {
		t.Errorf("created %q, %v; want Relay voip-ns1/relay-4 on worker-a", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "relays/relay-4.json")); err != nil || string(b) != "{\"kind\": \"Relay\"}\n" {
		t.Errorf("relays/relay-4.json = %q, %v; want the Relay", b, err)
	}
}

// The lab's unschedulable holds only for a Pod with no node that no
// worker could allocate its claim, as demo.sh's does on kind.
func TestLabUnschedulable(t *testing.T) {
	for _, tc := range []struct {
		pod  string
		want bool
	}{
		{`{"spec": {}, "status": {"conditions": [{"type": "PodScheduled", "reason": "Unschedulable", "message": "2 cannot allocate all claims"}]}}`, true},
		{`{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "PodScheduled", "reason": "Unschedulable", "message": "2 cannot allocate all claims"}]}}`, false},
		{`{"spec": {}, "status": {"conditions": [{"type": "PodScheduled", "reason": "Unschedulable", "message": "3 Insufficient cpu"}]}}`, false},
		{`{"spec": {}, "status": {"conditions": [{"type": "PodScheduled", "reason": "SchedulerError", "message": "2 cannot allocate all claims"}]}}`, false},
	} {
		script := "kubectl() { [[ \" $* \" != *\" get -n voip-ns1 pod relay-5 -o json \"* ]] || echo \"$POD\"; }\nunschedulable voip-ns1 relay-5"
		if b, _, err := labRun(t, t.TempDir(), script, "POD="+tc.pod); (err == nil) != tc.want {
			t.Errorf("unschedulable of %s = %v, want it to hold: %v\n%s", tc.pod, err, tc.want, b)
		}
	}
}

// A lab run that fails while call X is placed stops path lab-call, which
// would hold the runner's lab lock on fd 3 until the call ends.
func TestLabCallStoppedOnExit(t *testing.T) {
	out := t.TempDir()
	script := `trap drv_exit EXIT
exec 3>"$out/lab.lock"
flock 3
x_start 1
echo "${placing[0]}" >"$out/path.pid"
fail "an early way out"`
	if b, _, err := labRun(t, out, script, "PATH_SLEEP=40"); err == nil || !strings.Contains(b, "an early way out") {
		t.Fatalf("driver = %v, want the fail:\n%s", err, b)
	}
	f, err := os.Open(filepath.Join(out, "lab.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lab lock: %v, want it free", err)
	}
	_ = f.Close()
	b, err := os.ReadFile(filepath.Join(out, "path.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if !proctest.Exited(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("path lab-call %d still runs after the driver exited", pid)
	}
}

// M11 runs on the lab, M12 has no driver, and M10 needs its variant. M05's
// driver sources the file.
func TestLabCases(t *testing.T) {
	for _, c := range []string{"M05", "M11"} {
		if b, _, err := labRun(t, t.TempDir(), "", "GATEFAULT_CASE="+c); err != nil {
			t.Errorf("%s: %v, want it accepted:\n%s", c, err, b)
		}
	}
	direct := exec.Command("../gatefault-lab.sh", t.TempDir())
	direct.Env = append(os.Environ(), "STAGE="+t.TempDir(), "GATEFAULT_CASE=M05")
	if b, err := direct.CombinedOutput(); err == nil || !strings.Contains(string(b), "usage:") {
		t.Errorf("gatefault-lab.sh run for M05: %v, want its usage:\n%s", err, b)
	}
	b, _, err := labRun(t, t.TempDir(), "", "GATEFAULT_CASE=M10")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(b, "M10 needs GATEFAULT_VARIANT") {
		t.Errorf("M10 without a variant: %v, want exit 2:\n%s", err, b)
	}
	for _, env := range [][]string{{"GATEFAULT_CASE=M12"}, {"GATEFAULT_CASE="}} {
		b, _, err = labRun(t, t.TempDir(), "", env...)
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(b, "usage:") {
			t.Errorf("%q: %v, want exit 2 with the usage:\n%s", env, err, b)
		}
	}
}
