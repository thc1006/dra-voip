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

package m05

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// labDriver runs script after sourcing m05lab.sh with env, the output
// directory out and a stage and lab state of its own. It returns the output,
// the stage and the directory of the lab's build.
func labDriver(t *testing.T, out, script string, env ...string) (output, stage, build string, err error) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	stage, state := t.TempDir(), t.TempDir()
	build = filepath.Join(state, "builds", "b1")
	for name, s := range map[string]string{
		filepath.Join(stage, "gatefault-hold.sh"): "", filepath.Join(stage, "bin", "sipcase"): "#!/bin/sh\necho \"$@\"\n",
		filepath.Join(state, "current"): "b1\n", filepath.Join(build, "ssh", "id_ed25519"): "",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", `source "$1/test/e2e/g2/m05lab.sh" "$2"`+"\n"+script, "lab", repo, out)
	cmd.Env = slices.Concat(os.Environ(), []string{"GATEFAULT_VARIANT=planned", "STAGE=" + stage, "LAB_STATE=" + state}, env)
	b, err := cmd.CombinedOutput()
	return string(b), stage, build, err
}

// Each call goes through sipcase lab with m05.sh's scripts, as a run of its
// own that may start beside those of all the others. The lab takes the
// runs' IDs, and got reads a caller's log in the run of its call.
func TestLabPlace(t *testing.T) {
	out := t.TempDir()
	calls := [][4]string{{"c1", "1", "ua-a", "ua-b"}, {"c2", "1", "ua-c", "ua-d"}, {"c5", "1", "ua-e", "ua-f"}, {"c3", "1", "ua-g", "ua-h"},
		{"c4", "1", "ua-i", "ua-j"}, {"n1", "1", "ua-e", "ua-f"}}
	script := authorities + "node_sh() { echo \"$1: $2\"; }\n"
	for _, c := range calls {
		script += "place " + strings.Join(c[:], " ") + "\ngot " + c[0] + "-" + c[1] + " " + c[2] + " 180\n"
	}
	b, stage, build, err := labDriver(t, out, script+"wait")
	if err != nil {
		t.Fatalf("place = %v:\n%s", err, b)
	}
	flag := regexp.MustCompile(`-(run |beside=)(\S+) `)
	var runs, paths []string
	var besides [][]string
	for _, c := range calls {
		dir := filepath.Join(out, c[0]+"-"+c[1])
		got, err := os.ReadFile(dir + ".log")
		if err != nil {
			t.Fatal(err)
		}
		var run string
		var beside []string
		for _, m := range flag.FindAllStringSubmatch(string(got), -1) {
			if !lab.RunIDForm.MatchString(m[2]) {
				t.Errorf("%s: the lab refuses the run ID %q", dir, m[2])
			}
			if m[1] == "run " {
				run = m[2]
			} else {
				beside = append(beside, m[2])
			}
		}
		slices.Sort(beside)
		runs, besides = append(runs, run), append(besides, beside)
		paths = append(paths, "ua-1: grep -q 'recv SIP/2.0 180 .*INVITE)' /var/lib/dravoip/runs/"+run+"/"+c[2]+"/out/sip.log\n")
		a := dir + "/scripts/ua-a.json"
		callee := ""
		if _, err := os.Stat(dir + "/scripts/ua-b.json"); err == nil {
			callee = dir + "/scripts/ua-b.json"
		}
		want := "lab -ssh " + build + "/ssh -sipua " + stage + "/bin/sipua -out " + dir + " -a " + a + " -b " + callee + " -a-ua " + c[2] + " -b-ua " + c[3] + " -limit 10m\n"
		if rest := flag.ReplaceAllString(string(got), ""); rest != want {
			t.Errorf("sipcase got\n%s; want, but for the runs,\n%s", rest, want)
		}
	}
	if b != strings.Join(paths, "") {
		t.Errorf("got reads\n%s; want\n%s", b, strings.Join(paths, ""))
	}
	slices.Sort(runs)
	if len(slices.Compact(slices.Clone(runs))) != len(calls) {
		t.Errorf("runs %q, want one for each call", runs)
	}
	for i, beside := range besides {
		if !slices.Equal(beside, runs) {
			t.Errorf("%v starts beside %q, want %q", calls[i], beside, runs)
		}
	}
}

// The hold helper waits 300 s for c3's hit in a formal run too.
func TestLabHitLimit(t *testing.T) {
	b, _, _, err := labDriver(t, t.TempDir(), `echo "$hit_limit"`, "G3_PURPOSE=formal", "G3_SERIES=2", "G3_ATTEMPT=3", "G3_SEED=5")
	if err != nil || b != "300\n" {
		t.Errorf("hit_limit of a formal run = %q, %v, want 300", b, err)
	}
}

// The driver reads a caller's steps from sipcase lab's copy, and that R
// carries c1 from R's log.
func TestLabReadsUAs(t *testing.T) {
	out := t.TempDir()
	if b, _, _, err := labDriver(t, out, `[[ $(steps_file c3-1 ua-g) == "$out/c3-1/live/ua-g/steps.jsonl" ]]
: >"$out/relay-R.log"
if carried "$ns" "$r_pod"; then exit 1; fi
echo "Confirmed peer address" >"$out/relay-R.log"
carried "$ns" "$r_pod"`); err != nil {
		t.Errorf("driver: %v\n%s", err, b)
	}
}

// The triggers of c4 and c3 go to ua-1 in one ssh, c4's first.
func TestLabFire(t *testing.T) {
	b, _, _, err := labDriver(t, t.TempDir(), `run_id=([c3-1]=r3 [c4-1]=r4)
node_sh() { echo "$1: $2"; }
fire_c4_c3`)
	const want = "ua-1: touch /var/lib/dravoip/runs/r4/triggers/m05-c4-invite && sleep 0.2 && touch /var/lib/dravoip/runs/r3/triggers/m05-c3-invite\n"
	if err != nil || b != want {
		t.Errorf("fire_c4_c3 = %v, ran\n%s; want\n%s", err, b, want)
	}
}

// Before a planned drain the triggers go out 0.3 s early, counted from the
// last heartbeat of dra-voip-node on R's node.
func TestLabRound(t *testing.T) {
	out := t.TempDir()
	if b, _, _, err := labDriver(t, out, `node_log() {
  [[ $* == "worker-a --all-containers" ]] || return 1
  cat <<'EOF'
I1225 a line of the log
dravoip-event {"kind":"epoch-status","realtime":7000000000,"data":{"to":"Serving"}}
dravoip-event {"kind":"external-lock","realtime":9000000000,"data":{"holder":"heartbeat"}}
dravoip-event {"kind":"external-lock","realtime":9800000000,"data":{"holder":"SyncTightenings"}}
dravoip-event {"kind":"block-state","realtime":9900000000,"data":{"to":"Serving"}}
EOF
}
await() { :; }
fire_c4_c3() { :; }
call_id() { echo x; }
on_r() { :; }
to_round() { echo "$1" >"$out/round"; }
c3_lands`); err != nil {
		t.Fatalf("c3_lands = %v:\n%s", err, b)
	}
	if b, err := os.ReadFile(filepath.Join(out, "round")); err != nil || string(b) != "8700000000\n" {
		t.Errorf("to_round got %q, %v; want 8700000000", b, err)
	}
	if b, _, _, err := labDriver(t, t.TempDir(), "node_log() { :; }\nround_at"); err == nil || !strings.Contains(b, "logged no heartbeat") {
		t.Errorf("round_at without a heartbeat = %v, want its fail:\n%s", err, b)
	}
}

// The run starts R before the calls, stops labcap before it keeps the
// files, and fails for what went wrong only at its end. A formal run has
// netem on c1's UAs.
func TestLabRunOrder(t *testing.T) {
	const script = `
capture_kill() { :; }
m05_files() { capture_stop bridge.pcap; echo m05_files >>"$out/calls"; }
for f in g2_relay lab_r m05_run; do eval "$f() { echo \"$f \$*\" >>\"\$out/calls\"; }"; done
labcap_stop() {
  echo labcap_stop >>"$out/calls"
  mkdir "$out/capture"
  echo frames >"$out/capture/bridge.pcap"
  echo media >"$out/capture/relay-worker-a.pcap"
  echo "media counts" >"$out/capture/relay-worker-a.stderr"
  [[ -z $counts ]] || echo counts >"$out/capture/tcpdump.stderr"
  echo "$rc" >"$out/labcap.exit"
}
drv_up() { echo "drv_up ${drv_labcap[*]}" >>"$out/calls"; }
eval "$(sed -n '/^\[\[ ${BASH_SOURCE/,$p' "$here/m05lab.sh" | tail -n +2)"`
	const calls = "\ng2_relay voip-ns1 relay-1 worker-a\nlab_r \nm05_run \nlabcap_stop\nm05_files\n"
	for _, tc := range []struct{ name, vars, labcap, want string }{
		{"a check", "late= rc=0 counts=1", "", ""},
		{"a check under netem", "late= rc=0 counts=1 M05_NETEM=1", "-netem ua-a,ua-b", ""},
		{"formal", "late= rc=0 counts=1 G3_PURPOSE=formal", "-netem ua-a,ua-b", ""},
		{"R's end did not come", "late='no end' rc=0 counts=1", "", "no end"},
		{"labcap failed", "late= rc=1 counts=1", "", "labcap failed"},
		{"no counts", "late= rc=0 counts=", "", "no counts of the bridge's capture"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			b, _, _, err := labDriver(t, out, tc.vars+script)
			if (err == nil) != (tc.want == "") || !strings.Contains(b, tc.want) {
				t.Errorf("run = %v, want %q:\n%s", err, tc.want, b)
			}
			if got, err := os.ReadFile(filepath.Join(out, "calls")); err != nil || string(got) != "drv_up "+tc.labcap+calls {
				t.Errorf("calls\n%s%v; want labcap's flags %q and\n%s", got, err, tc.labcap, calls)
			}
			for name, want := range map[string]string{"bridge.pcap": "frames\n", "rtp.pcap": "media\n", "rtp.pcap.stderr": "media counts\n"} {
				if got, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(got) != want {
					t.Errorf("%s = %q, %v; want labcap's %q", name, got, err, want)
				}
			}
		})
	}
}

// A driver that ends early stops its calls, and labcap only once sipcase lab
// has stopped their UAs.
func TestLabStopsCalls(t *testing.T) {
	out := t.TempDir()
	b, _, _, err := labDriver(t, out, authorities+`
cat >"$STAGE/bin/sipcase" <<'EOF'
#!/bin/bash
trap 'sleep 0.3; echo "UAs stopped" >>"$OUT/calls"; exit 1' TERM
echo up >>"$OUT/up"
while :; do sleep 0.1; done
EOF
export OUT=$out
lab_logs() { :; }
labcap_stop() { echo "labcap stopped" >>"$out/calls"; }
drv_up() { trap drv_exit EXIT; at_exit labcap_stop; }
g2_relay() { :; }
lab_r() { :; }
m05_run() {
  place c1 1 ua-a ua-b
  place c2 1 ua-c ua-d
  await 20 "both calls" eval '(($(grep -c up "$out/up") == 2))'
  fail "c3 did not land"
}
eval "$(sed -n '/^\[\[ ${BASH_SOURCE/,$p' "$here/m05lab.sh" | tail -n +2)"`)
	if err == nil || !strings.Contains(b, "c3 did not land") {
		t.Errorf("run = %v, want its fail:\n%s", err, b)
	}
	const want = "UAs stopped\nUAs stopped\nlabcap stopped\n"
	if got, err := os.ReadFile(filepath.Join(out, "calls")); err != nil || string(got) != want {
		t.Errorf("the exit did\n%s%v; want\n%s", got, err, want)
	}
}
