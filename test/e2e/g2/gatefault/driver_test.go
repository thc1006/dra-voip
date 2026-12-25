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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stubs are commands on the driver's PATH. podman unshare runs its
// command below a child of its own, as the real one does, so the exit's
// stop of the background PID does not reach tcpdump.
var stubs = map[string]string{
	"podman":  "#!/bin/sh\nshift\nsh -c '\"$@\" & wait' _ \"$@\" &\nwait\n",
	"nsenter": "#!/bin/sh\nwhile [ \"$1\" != -n ]; do shift; done\nshift\nexec \"$@\"\n",
	// A background job ignores SIGINT, so bash could not trap it; tcpdump
	// sets its own handler, as perl does here.
	"tcpdump": "#!/usr/bin/perl\n\"@ARGV\" =~ / -B 16384 / or die \"no -B 16384: @ARGV\\n\";\n$| = 1;\n$SIG{INT} = sub { print STDERR \"0 packets captured\\n\"; exit 0 };\nprint STDERR \"listening on lo\\n\";\nsleep 1 while 1;\n",
}

// A run that fails after starting a capture stops its tcpdump on the way
// out.
func TestCaptureStoppedOnExit(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin, out := t.TempDir(), t.TempDir()
	for name, s := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
trap drv_exit EXIT
worker=w runtime=echo
capture c.txt lo -A udp
cp "$out/c.txt.pid" "$out/tcpdump.pid"
fail "an early way out"`
	cmd := exec.Command("bash", "-c", script, "capture", repo, out)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "an early way out") {
		t.Fatalf("driver = %v, want the fail:\n%s", err, b)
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
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		select {
		case <-deadline:
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("tcpdump %d still runs after the driver exited", pid)
		case <-tick.C:
		}
	}
}

// The run disarms R, then removes the release files; the exit's disarm
// must not create them again.
func TestDisarmOnce(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
r_sh() { echo "$1" >>"$out/r_sh"; }
echo '[{"point": "gate/offer-admitted", "action": "pause", "file": "/var/lib/dra-voip/journal/release-gate-offer-admitted", "count": 1}]' >"$out/faults.json"
disarm
disarm`
	if b, err := exec.Command("bash", "-c", script, "disarm", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("disarm: %v\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "r_sh"))
	if err != nil || strings.Count(string(b), "release-gate-offer-admitted") != 1 {
		t.Errorf("R's node got %q, %v; want one release", b, err)
	}
}

// A disarm whose command failed is tried again by the exit.
func TestDisarmRetried(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
r_sh() { echo "$1" >>"$out/r_sh"; [[ $(wc -l <"$out/r_sh") -gt 1 ]]; }
echo '[{"point": "gate/offer-admitted", "action": "pause", "file": "/var/lib/dra-voip/journal/release-gate-offer-admitted", "count": 1}]' >"$out/faults.json"
disarm || true
disarm
disarm`
	if b, err := exec.Command("bash", "-c", script, "disarm", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("disarm: %v\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "r_sh"))
	if err != nil || strings.Count(string(b), "release-gate-offer-admitted") != 2 {
		t.Errorf("R's node got %q, %v; want the failed release and one more", b, err)
	}
}

// The hold helper needs relay-3's pod sandbox, keeps its stderr, whose
// first line is its PID, and is stopped by the exit.
func TestStartHelper(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sandbox, want string
	}{
		{"no sandbox", "", "no ready pod sandbox of relay-3"},
		{"sandbox", "sb1", "samples_stop w hold.stderr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
worker=w uid=u1 ns=voip-ns1
node_sh() { if [[ $2 == crictl* ]]; then echo "$SANDBOX"; else echo "# pid 7 70" >&2; fi; }
start_helper
wait
printf '%s\n' "${drv_exits[@]}"`
			cmd := exec.Command("bash", "-c", script, "helper", repo, out)
			cmd.Env = append(os.Environ(), "SANDBOX="+tc.sandbox)
			b, _ := cmd.CombinedOutput()
			if !strings.Contains(string(b), tc.want) {
				t.Errorf("driver printed %q, want %q", b, tc.want)
			}
			if tc.sandbox == "" {
				return
			}
			if e, err := os.ReadFile(filepath.Join(out, "hold.stderr")); err != nil || string(e) != "# pid 7 70\n" {
				t.Errorf("hold.stderr = %q, %v; want the helper's PID line", e, err)
			}
		})
	}
}

// capture_stop ends tcpdump and removes its PID file, so that the exit
// does not signal a PID another process may have by then.
func TestCaptureStop(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin, out := t.TempDir(), t.TempDir()
	for name, s := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
worker=w runtime=echo
capture c.txt lo -A udp
cp "$out/c.txt.pid" "$out/tcpdump.pid"
capture_stop c.txt`
	cmd := exec.Command("bash", "-c", script, "capture", repo, out)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("driver: %v\n%s", err, b)
	}
	if _, err := os.Stat(filepath.Join(out, "c.txt.pid")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("c.txt.pid after capture_stop: %v, want it removed", err)
	}
	b, err := os.ReadFile(filepath.Join(out, "tcpdump.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	// tcpdump exits after its counts, and its parent reaps it later.
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
	defer tick.Stop()
	for !exited(pid) {
		select {
		case <-deadline:
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("tcpdump %d runs after capture_stop", pid)
		case <-tick.C:
		}
	}
}

// A run that exits while a loop on the node still waits, the squatter for
// the helper's gone file or arm_new for R's journal directory, stops it.
func TestNodeLoopStoppedOnExit(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ start, log string }{
		{"squatter; early", "squatter.log"},
		{"add_relay() { early; }; leaks() { :; }; gatefault() { echo '[]'; }; held_r", "armed-uid"},
	} {
		t.Run(tc.log, func(t *testing.T) {
			out := t.TempDir()
			script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
trap drv_exit EXIT
mkdir "$out/journal"
# As with ssh or podman exec, the loop is no child of node_sh's caller.
# Without the return, bash 5.3 runs sh in place of bg's subshell, and
# stop's pkill -P reaches the loop.
node_sh() { sh -c 'bash -c "$1" & wait $!' _ "${2//\/var\/lib\/dra-voip\/journal/$out/journal}" || return; }
early() {
  for _ in {1..50}; do [[ -s $out/` + tc.log + ` ]] && break; sleep 0.1; done
  fail "an early way out"
}
ns=ns worker=w uid=u1 backend=2223
` + tc.start
			cmd := exec.Command("bash", "-c", script, "loop", repo, out)
			// A loop left running holds cmd's output open until it ends.
			cmd.WaitDelay = time.Second
			if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "an early way out") {
				t.Fatalf("driver = %v, want the fail:\n%s", err, b)
			}
			b, err := os.ReadFile(filepath.Join(out, tc.log))
			if err != nil {
				t.Fatal(err)
			}
			var pid int
			if _, err := fmt.Sscanf(string(b), "# pid %d", &pid); err != nil {
				t.Fatalf("%s %q: %v", tc.log, b, err)
			}
			tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
			defer tick.Stop()
			for !exited(pid) {
				select {
				case <-deadline:
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Fatalf("the loop %d still waits after the driver exited", pid)
				case <-tick.C:
				}
			}
		})
	}
}

// A run that fails after m10_a stops call A's path call on its way out.
func TestCallAStoppedOnExit(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
trap drv_exit EXIT
# Shaped as lib.sh's path: the call runs below a subshell, and here
# below one more shell.
path() { (cd / && sh -c 'sleep 600 & echo $! >"$1"; wait' _ "$out/a.pid"); }
await() { :; }
landed() { x=a1; }
add_relay() { :; }
kc() { :; }
claim() { echo '{}'; }
name=n subnet=s cp_ip=c ns=ns ns2=ns2 worker2=w2
m10_a
for _ in {1..50}; do [[ -s $out/a.pid ]] && break; sleep 0.1; done
fail "an early way out"`
	if b, err := exec.Command("bash", "-c", script, "calla", repo, out).CombinedOutput(); err == nil || !strings.Contains(string(b), "an early way out") {
		t.Fatalf("driver = %v, want the fail:\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "a.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
	defer tick.Stop()
	for !exited(pid) {
		select {
		case <-deadline:
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("call A's path call %d still runs after the driver exited", pid)
		case <-tick.C:
		}
	}
}

// The exit stops only calls that are still the driver's children: bash
// reaps a call that ended, and its PID may then be another process's.
func TestCallsStopOnlyDriverChildren(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var others []string
	for range 2 {
		p := exec.Command("sleep", "60")
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = p.Process.Kill()
			_ = p.Wait()
		})
		others = append(others, strconv.Itoa(p.Process.Pid))
	}
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
trap 'drv_exit || echo "left ${#placing[@]} [$placing_a]"' EXIT
placing_a=$3 placing=("$4")
fail "an early way out"`
	b, err := exec.Command("bash", "-c", script, "calls", repo, t.TempDir(), others[0], others[1]).CombinedOutput()
	if err == nil || !strings.Contains(string(b), "an early way out") {
		t.Fatalf("driver = %v, want the fail:\n%s", err, b)
	}
	if !strings.Contains(string(b), "left 0 []") {
		t.Errorf("driver output %q, want placing and placing_a cleared", b)
	}
	for _, p := range others {
		pid, _ := strconv.Atoi(p)
		if exited(pid) {
			t.Errorf("process %d, not the driver's, was stopped at the exit", pid)
		}
	}
}

// held_r arms the journal directory that Prepare makes once R is added,
// fails when it was another claim's or could not be written, and disarms
// what it armed on its way out.
func TestHeldR(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	const faults = `[{"point": "relay/before-child", "file": "/x/release-relay-before-child"}]`
	for _, tc := range []struct {
		name, claim, prepare string
		want                 string // held_r's failure, "" for none
	}{
		{name: "R's claim", claim: "u9", prepare: `mkdir "$j/u9"`},
		{name: "another claim", claim: "u8", prepare: `mkdir "$j/u9"`, want: "claim u9 was armed, not R's"},
		{name: "faults.json not written", claim: "u9", prepare: `mkdir -p "$out/new/faults.json.tmp"; mv "$out/new" "$j/u9"`,
			want: "R's journal directory was not armed"},
		{name: "a failure once R is armed", claim: "u9", want: "an early way out",
			prepare: `mkdir "$j/u9"; for _ in {1..50}; do [[ -e $j/u9/faults.json ]] && break; sleep 0.1; done; fail "an early way out"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
trap drv_exit EXIT
j=$out/journal worker=w ns=ns
mkdir -p "$j/u1"
node_sh() { bash -c "${2//\/var\/lib\/dra-voip\/journal/$j}"; }
leaks() { :; }
gatefault() { echo '` + faults + `'; }
add_relay() { ` + tc.prepare + `; }
claim() { echo '{"metadata": {"uid": "` + tc.claim + `"}}'; }
await() { [[ $1 == 10 ]] || cp "$j/$uid/faults.json" "$out/seen"; }
held_r`
			b, err := exec.Command("bash", "-c", script, "held", repo, out).CombinedOutput()
			if (err == nil) != (tc.want == "") || !strings.Contains(string(b), tc.want) {
				t.Errorf("held_r = %v, want failure %q:\n%s", err, tc.want, b)
			}
			if tc.want == "" {
				if b, err := os.ReadFile(filepath.Join(out, "seen")); err != nil || string(b) != faults {
					t.Errorf("R's faults.json = %q, %v; want %q", b, err, faults)
				}
			}
			if _, err := os.Stat(filepath.Join(out, "journal", "u9", "release-relay-before-child")); err != nil {
				t.Errorf("the hold is not released: %v", err)
			}
			if left, _ := filepath.Glob(filepath.Join(out, "journal", "*", "faults.json")); len(left) != 0 {
				t.Errorf("held_r left %q", left)
			}
		})
	}
}

// exited reports whether pid is gone or a zombie: a call killed after its
// parent waits for pid 1 to reap it.
func exited(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	_, state, _ := strings.Cut(string(b), ") ")
	return strings.HasPrefix(state, "Z")
}

// The reuse check goes on to the watches' end when relay-4 or relay-5
// does not do as it should, and keeps the first reason for the judge.
func TestKeptMissed(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, relay4, relay5, want string }{
		{"as it should", "true", "true", "none"},
		{"relay-4 not Ready", "false", "true", "relay-4 is not Ready"},
		{"relay-5 allocated", "true", "false", "relay-5 did not stay without a block"},
		{"both", "false", "false", "relay-4 is not Ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
quarantined() { :; }
tainted() { :; }
watch_to() { :; }
add_relay() { :; }
sleep() { :; }
kc() { "$relay4"; }
unschedulable() { "$relay5"; }
end_watches() { echo "watched to the end"; }
try_await() { unschedulable; }
relay4=$3 relay5=$4 worker=w ns=voip-ns1
kept
cat "$out/reuse-missed.txt"`
			b, err := exec.Command("bash", "-c", script, "kept", repo, t.TempDir(), tc.relay4, tc.relay5).CombinedOutput()
			if want := "watched to the end\n" + tc.want + "\n"; err != nil || string(b) != want {
				t.Errorf("kept printed %q, %v; want %q", b, err, want)
			}
		})
	}
}

// landed takes X's Call-ID from R's gate, skipping call A's.
func TestLanded(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, live, a, want string }{
		{"first offer", "d7:call-id5:xxxxx7:command5:offere\n", "", "x=xxxxx"},
		{"after A", "d7:call-id5:aaaaa7:command5:offere\nd7:call-id5:aaaaa6:result2:oke\nd7:call-id5:xxxxx7:command5:offere\n", "aaaaa", "x=xxxxx"},
		{"only A", "d7:call-id5:aaaaa7:command5:offere\n", "aaaaa", "none x="},
		{"no offer", "d7:command4:pinge\n", "", "none x="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			if err := os.WriteFile(filepath.Join(out, "gate-live.txt"), []byte(tc.live), 0o600); err != nil {
				t.Fatal(err)
			}
			script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
a_call=$3 x=stale
if landed; then echo "x=$x"; else echo "none x=$x"; fi`
			b, err := exec.Command("bash", "-c", script, "landed", repo, out, tc.a).CombinedOutput()
			if got := strings.TrimSpace(string(b)); err != nil || got != tc.want {
				t.Errorf("landed printed %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// M11's faults.json holds two points: disarm releases both in one
// command that R's node can run.
func TestDisarmTwoPoints(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
r_sh() { bash -n -c "$1" && echo "$1" >>"$out/r_sh"; }
gatefault() { (cd "$1" && go run ./test/e2e/g2/gatefault/cmd/gatefault "${@:2}"); }
gatefault "$1" faults M11 >"$out/faults.json"
disarm`
	if b, err := exec.Command("bash", "-c", script, "disarm", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("disarm: %v\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "r_sh"))
	if err != nil || !strings.Contains(string(b), "release-drain-before-close release-gate-offer-admitted;") {
		t.Errorf("R's node got %q, %v; want both release files in one command", b, err)
	}
}
