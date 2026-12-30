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
	"tcpdump": "#!/usr/bin/perl\n\"@ARGV\" =~ / -B 16384 / or die \"no -B 16384: @ARGV\\n\";\n$| = 1;\n$SIG{USR1} = sub { print STDERR \"tcpdump: 0 packets captured, 2 packets received by filter, 0 packets dropped by kernel\\n\" };\n$SIG{INT} = sub { select undef, undef, undef, 0.3; print STDERR \"0 packets captured\\n\"; exit 0 };\nprint STDERR \"listening on lo\\n\";\nsleep 1 while 1;\n",
}

// A run that fails after starting a capture, whose tcpdump then printed
// its first counts, stops it on the way out.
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
	if b, err := os.ReadFile(filepath.Join(out, "c.txt.stderr")); !strings.HasPrefix(string(b), "listening on lo\ntcpdump: 0 packets captured, 2 packets received") {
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
	for !exited(pid) {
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
node_sh() { if [[ $2 == crictl* ]]; then echo "$SANDBOX"; else echo "# pid 7 70" >&2; echo "$2" >"$out/sent"; fi; }
hit_limit=77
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
			if s, err := os.ReadFile(filepath.Join(out, "sent")); err != nil || !strings.Contains(string(s), "/u1 sb1 '' '' '' '' '' '' '' 77\n") {
				t.Errorf("the helper was started with\n%s%v; want 77 s for the hit", s, err)
			}
		})
	}
}

// The squatter waits twice as long as the hold helper for its file.
func TestSquatterLimit(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
worker=w uid=u1 backend=2223
node_sh() { echo "$2"; }
hit_limit=900
squatter
wait`
	if b, err := exec.Command("bash", "-c", script, "squatter", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("squatter: %v\n%s", err, b)
	}
	if b, err := os.ReadFile(filepath.Join(out, "squatter.log")); err != nil || !strings.Contains(string(b), "end=$((SECONDS + 1800))\n") {
		t.Errorf("the squatter was started with\n%s%v; want 1800 s for its file", b, err)
	}
}

// dialogs samples for the seconds it is given, or 900.
func TestDialogsLimit(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for arg, want := range map[string]string{"": "end=$((SECONDS + 900));", "1500": "end=$((SECONDS + 1500));"} {
		out := t.TempDir()
		script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
kc() { echo cp; }
node_sh() { echo "$2" >"$out/sent"; echo end; }
dialogs ` + arg + `
wait`
		if b, err := exec.Command("bash", "-c", script, "dialogs", repo, out).CombinedOutput(); err != nil {
			t.Fatalf("dialogs %s: %v\n%s", arg, err, b)
		}
		if b, err := os.ReadFile(filepath.Join(out, "sent")); err != nil || !strings.HasPrefix(string(b), want) {
			t.Errorf("dialogs %s started the sampler with\n%s%v; want %q", arg, b, err, want)
		}
	}
}

// capture_stop ends tcpdump, waits for its counts and removes its PID file,
// so that the exit does not signal a PID another process may have by then.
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
	if b, err := os.ReadFile(filepath.Join(out, "c.txt.stderr")); !strings.HasSuffix(string(b), "\n0 packets captured\n") {
		t.Errorf("tcpdump printed %q, %v; want its counts at the end", b, err)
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
add_relay() { :; }
kc() { :; }
claim() { echo '{}'; }
name=n subnet=s cp_ip=c ns=ns ns2=ns2 worker2=w2 x=a1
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
	if !exitsWithin(pid, 5*time.Second) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("call A's path call %d still runs after the driver exited", pid)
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

// held_r arms the journal directory that Prepare makes for R, but not
// while it is still root's. It fails when the directory was another
// claim's or could not be written, and disarms what it armed on its way
// out.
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
		{name: "R's directory is root's at first", claim: "u9",
			prepare: `touch "$out/root"; mkdir "$j/u9"; sleep 0.3; [[ ! -e $j/u9/faults.json ]] || fail "armed too early"; rm "$out/root"`},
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
# The directories are root's while $out/root is there.
node_sh() { bash -c "stat() { [[ -e $out/root ]] && echo 0 || echo 10001; }; ${2//\/var\/lib\/dra-voip\/journal/$j}"; }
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

// exited reports whether pid is gone or a zombie: an orphan that has ended
// waits for its reaper.
func exited(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	_, state, _ := strings.Cut(string(b), ") ")
	return strings.HasPrefix(state, "Z")
}

// exitsWithin reports whether pid is gone, or is after d.
func exitsWithin(pid int, d time.Duration) bool {
	tick, end := time.NewTicker(10*time.Millisecond), time.After(d)
	defer tick.Stop()
	for !exited(pid) {
		select {
		case <-end:
			return false
		case <-tick.C:
		}
	}
	return true
}

// The reuse check goes on to the watches' end when relay-4 or relay-5
// does not do as it should, and keeps the first reason for the judge and
// the time the wait ended, if the node gives it.
func TestKeptMissed(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, relay4, relay5, end, want string }{
		{"as it should", "true", "true", "1797000000000000180", "none"},
		{"relay-4 not Ready", "false", "true", "1797000000000000180", "relay-4 is not Ready"},
		{"relay-5 allocated", "true", "false", "1797000000000000180", "relay-5 did not stay without a block"},
		{"both", "false", "false", "1797000000000000180", "relay-4 is not Ready"},
		{"no time from the node", "true", "true", "", "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
quarantined() { :; }
tainted() { :; }
watch_to() { :; }
add_relay() { :; }
step() { :; }
sleep() { [[ $1 != 180 ]] || now=$at; }
node_sh() { [[ -n $now ]] && echo "$now"; }
kc() { "$relay4"; }
unschedulable() { "$relay5"; }
end_watches() { echo "watched to the end after $(jq .end "$out/window.json")"; }
try_await() { unschedulable; }
relay4=$3 relay5=$4 at=$5 worker=w ns=voip-ns1 now=0
kept
cat "$out/reuse-missed.txt"`
			b, err := exec.Command("bash", "-c", script, "kept", repo, t.TempDir(), tc.relay4, tc.relay5, tc.end).Output()
			if want := "watched to the end after " + tc.end + "\n" + tc.want + "\n"; err != nil || string(b) != want {
				t.Errorf("kept printed %q, %v; want %q", b, err, want)
			}
		})
	}
}

// run_case gets to "done" for M10, armed and as a control run, which the
// judge must not pass, for M11, whose X may have to be prepared before R's
// drain is held, for M17's before-child variant, which kind_r armed
// and which places no call X, and for NG11, which arms R in its tombstone
// variant alone. An armed run that the judge does not pass fails. Each
// leaves R disarmed.
func TestRunCase(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	const (
		captures = `capture backend.pcap lo -w - tcp port 2223
capture gate.pcap any -w - udp port 2224 or (udp and ip[6:2] & 0x1fff != 0 and host 10.0.0.2 and host 10.0.0.1)
capture gate-live.txt any -A udp port 2224
`
		left = `capture_stop backend.pcap
capture_stop gate.pcap
capture_stop gate-live.txt
`
		m10 = "leaks\n" + captures + `m10_a
gatefault faults M10
start_helper  drain /var/log/pods/ns_relay-3_p1/relay/0.log
x_start 1
x_start 2
await 30 the fault's hit
m10_drain
await 300 Ended RelayEpoch of relay-3
` + left + "gatefault judge M10\n"
		ng11 = `watch_to relayepochs-watch.json relayepochs
dialogs 900
x_start 1
x_start 2
ng11_drain
await 300 Ended RelayEpoch of relay-3
dialogs_stop
end_watches
relay_epoch u9
`
	)
	for _, tc := range []struct {
		name, env, setup, want string
		fails                  bool
	}{
		{"M10", "GATEFAULT_CASE=M10 GATEFAULT_VARIANT=planned GATEFAULT_ARM=1", "", m10, false},
		{"M10 not passed", "GATEFAULT_CASE=M10 GATEFAULT_VARIANT=planned GATEFAULT_ARM=1", "judged_rc=1", m10, true},
		// What was read of R's journal is not kept as the whole.
		{"M10 with a cut read of R's journal", "GATEFAULT_CASE=M10 GATEFAULT_VARIANT=planned GATEFAULT_ARM=1",
			`fake_runtime() { [[ $* != *ng.journal ]] || { printf jour; return 1; }; node_sh "$2" "${*:3}"; }`, strings.TrimSuffix(m10, "gatefault judge M10\n"), true},
		{"M10 control", "GATEFAULT_CASE=M10 GATEFAULT_VARIANT=planned GATEFAULT_ARM=0", "judged_rc=1", "leaks\n" + captures + `m10_a
x_start 1
x_start 2
m10_drain
await 300 Ended RelayEpoch of relay-3
` + left + "gatefault judge M10\n", false},
		{"M11", "GATEFAULT_CASE=M11 GATEFAULT_ARM=1", "", "leaks\n" + captures + `gatefault faults M11
x_ahead
start_helper  race /var/log/pods/ns_relay-3_p1/relay/0.log
m11_drain
await 30 the hold of R's drain
x_start 1
x_start 2
await 30 the fault's hit
await 300 Ended RelayEpoch of relay-3
` + left + "gatefault judge M11\n", false},
		{"M17 before-child", "GATEFAULT_CASE=M17 GATEFAULT_VARIANT=before-child GATEFAULT_ARM=1", `: >"$out/leaked-faults"; gatefault faults >"$out/faults.json"; cp "$out/faults.json" "$j"; : >"$out/calls"`,
			captures + `squatter connected squat
await 10 the squatter's start
start_helper 2223 squat
kept
samples_stop w squatter.log
` + left + "gatefault judge M17/before-child\n", false},
		{"NG11 delete-delay", "GATEFAULT_CASE=NG11 GATEFAULT_VARIANT=delete-delay GATEFAULT_ARM=1", "", "leaks\n" + captures + ng11 + left + "gatefault judge NG11/delete-delay\n", false},
		{"NG11 under netem", "GATEFAULT_CASE=NG11 GATEFAULT_VARIANT=delete-delay GATEFAULT_ARM=1", "hit_limit=900",
			"leaks\n" + captures + strings.Replace(ng11, "dialogs 900\n", "dialogs 1500\n", 1) + left + "gatefault judge NG11/delete-delay\n", false},
		{"NG11 early", "GATEFAULT_CASE=NG11 GATEFAULT_VARIANT=early GATEFAULT_ARM=1", "", "leaks\n" + captures + ng11 + left + "gatefault judge NG11/early\n", false},
		{"NG11 tombstone", "GATEFAULT_CASE=NG11 GATEFAULT_VARIANT=tombstone GATEFAULT_ARM=1", "", "leaks\n" + captures + "gatefault faults NG11/tombstone\n" +
			strings.Replace(ng11, "ng11_drain\n", "await 30 the fault's hit\nng11_drain\n", 1) + left + "gatefault judge NG11/tombstone\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
j=$out/journal/u9 worker=w ns=ns cp_ip=10.0.0.1 tries=0 judged_rc=0
mkdir -p "$j"
echo hit >"$j/fault-hits.log"
echo journal >"$j/ng.journal"
echo socket >"$j/ss-backend-squat.txt"
log() { echo "$*" >>"$out/calls"; }
for f in leaks capture capture_stop m10_a m10_drain m11_drain x_ahead start_helper squatter kept samples_stop watch_to dialogs ng11_drain dialogs_stop end_watches relay_epoch; do eval "$f() { log $f \"\$@\"; }"; done
await() { log await "$1" "$2"; }
node_sh() { bash -c "${2//\/var\/lib\/dra-voip\/journal/$out/journal}"; }
runtime=fake_runtime
fake_runtime() { node_sh "$2" "${*:3}"; }
node_log() { :; }
kc_watch() { :; }
kc() {
  case $* in
  *resourceClaimName*) echo c1 ;;
  *metadata.uid*) echo p1 ;;
  *resourceclaim*) echo '{"metadata": {"uid": "u9"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
  *resourceslices*) echo '{"items": [{"spec": {"nodeName": "w", "devices": [{"name": "b1",
    "attributes": {"localIP": {"string": "10.0.0.2"}, "gateIngressPort": {"int": 2224}, "relayBackendPort": {"int": 2223}}}]}}]}' ;;
  *) echo '{}' ;;
  esac
}
gatefault() {
  log gatefault "${@:1:2}"
  [[ $1 == judge ]] || { echo '[{"point": "p", "file": "/x/release-p"}]'; return; }
  return "$judged_rc"
}
# The first call X ends elsewhere.
x_start() {
  log x_start "$1"
  tries=$1
  sleep "0.$1" &
  placing=("$!")
}
landed() { ((tries == 2)) && x=x9; }
` + tc.setup + `
run_case`
			cmd := exec.Command("bash", "-c", script, "case", repo, out)
			cmd.Env = append(os.Environ(), strings.Fields(tc.env)...)
			b, err := cmd.CombinedOutput()
			if done := strings.HasSuffix(string(b), "done\n"); done == tc.fails || (err != nil) != tc.fails {
				t.Fatalf("run_case = %v, want it to fail: %t, and else to end with done:\n%s", err, tc.fails, b)
			}
			files := map[string]string{"calls": tc.want, "fault-hits.log": "hit\n", "ng.journal": "journal\n"}
			if strings.Contains(tc.setup, "fake_runtime()") {
				delete(files, "ng.journal")
				if kept, _ := filepath.Glob(filepath.Join(out, "ng.journal*")); kept != nil {
					t.Errorf("a cut read of R's journal left %q", kept)
				}
			}
			for name, want := range files {
				if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) != want {
					t.Errorf("%s = %v\n%swant\n%s", name, err, b, want)
				}
			}
			if left, err := os.ReadDir(filepath.Join(out, "journal", "u9")); err != nil || len(left) != 1 || left[0].Name() != "ng.journal" {
				t.Errorf("R's journal directory has %v, %v; want ng.journal alone", left, err)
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

// The capture may show call A's offer only after R's log shows its media.
func TestCallAOfferLate(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
a_start() { (sleep 1; echo 'd7:call-id5:aaaaa7:command5:offere' >"$out/gate-live.txt") & }
r2_add() { :; }
ns2=ns2
m10_a
echo "a_call=$a_call x=$x"`
	b, err := exec.Command("bash", "-c", script, "offerlate", repo, out).CombinedOutput()
	if got := strings.TrimSpace(string(b)); err != nil || got != "a_call=aaaaa x=" {
		t.Errorf("m10_a printed %q, %v; want call A's Call-ID and no X", got, err)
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

// m11_drain keeps the argv of the rtpengine that procs lists. Without
// one, it fails and deletes no Pod.
func TestM11Drain(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
worker=w comm=$3
kc() { [[ $1 != delete ]] || echo deleted >"$out/deleted"; }
node_sh() { [[ $2 != "crictl pods"* ]] || { echo sb1; return; }; bash -o pipefail -c "$2"; }
procs="procs() { echo \"$$ 7 $comm\"; }"
m11_drain`
	for _, tc := range []struct {
		comm string
		ok   bool
	}{{"rtpengine", true}, {"voip-relay", false}} {
		out := t.TempDir()
		b, err := exec.Command("bash", "-c", script, "m11drain", repo, out, tc.comm).CombinedOutput()
		if (err == nil) != tc.ok {
			t.Errorf("%s: m11_drain: %v\n%s", tc.comm, err, b)
		}
		if _, err := os.Stat(filepath.Join(out, "deleted")); (err == nil) != tc.ok {
			t.Errorf("%s: the Pod's delete: %v", tc.comm, err)
		}
		argv, err := os.ReadFile(filepath.Join(out, "rtpengine-argv"))
		if err != nil || strings.HasPrefix(string(argv), "bash -c ") != tc.ok || !tc.ok && len(argv) != 0 {
			t.Errorf("%s: rtpengine-argv %q, %v", tc.comm, argv, err)
		}
	}
}

// dialogs ends a kamcmd that hangs for longer than two pings of a relay take
// and leaves no end after it, and dialogs_stop waits for the sample in
// progress.
func TestDialogs(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin, out := t.TempDir(), t.TempDir()
	crictl := `#!/bin/bash
[[ $1 == exec ]] || { echo c1; exit; }
echo x >>"$OUT/calls"
case $(wc -l <"$OUT/calls") in
2) exec sleep 60 ;;
3) touch "$OUT/third" && sleep 0.5 ;;
esac
echo "$*"
`
	if err := os.WriteFile(filepath.Join(bin, "crictl"), []byte(crictl), 0o755); err != nil {
		t.Fatal(err)
	}
	// It keeps the limit in OUT/limits and ends the command after 3 s.
	const timeout = "#!/bin/bash\necho $1 >>$OUT/limits\nexec /usr/bin/timeout 3 \"${@:2}\"\n"
	if err := os.WriteFile(filepath.Join(bin, "timeout"), []byte(timeout), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
kc() { echo cp; }
node_sh() { bash -c "$2"; }
dialogs
until [[ -e $out/third ]]; do sleep 0.05; done
dialogs_stop
sed 's/^at [0-9]\{19\}$/at/' "$out/dialogs.log"`
	cmd := exec.Command("bash", "-c", script, "dialogs", repo, out)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "OUT="+out)
	b, err := cmd.CombinedOutput()
	const whole = "at\nexec c1 kamcmd dlg.list\nend\n"
	if want := whole + "at\n" + whole; err != nil || string(b) != want {
		t.Errorf("dialogs.log = %q, %v; want %q", b, err, want)
	}
	if b, err := os.ReadFile(filepath.Join(out, "limits")); err != nil || string(b) != "15\n15\n15\n" {
		t.Errorf("kamcmd's limits %q, %v; want 15 s for each of 3 samples", b, err)
	}
}

// In the tombstone variant ng11_drain holds R's drain until R left three
// rounds of the executor's pings unanswered and Kamailio sent it none for
// 2 s, and fails after 30 s.
func TestNG11DrainAfterPings(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// t counts half seconds from the drain.
	const script = `source "$1/test/e2e/g2/gatefault.sh" "$2"
first=$3 last=$4 held=$5 answers=$6 t=0
sleep() {
  [[ $1 == 0.5 ]] || return 0
  t=$((t + 1)) SECONDS=$((t / 2))
  ((t < 100)) || exit 9
  ((t < first || t > last || (t - first) % 2)) || echo "E..1_22_$t d7:command4:pinge" >>"$out/gate-live.txt"
  # The executor's round of each second.
  ((t % 2)) && return
  c=$(printf %026d $t | tr 0-9 A-J)
  for i in 1 2 3; do echo "E..$c d7:command4:pinge"; done >>"$out/gate-live.txt"
  [[ $answers == false ]] || echo "E..$c d6:result4:ponge" >>"$out/gate-live.txt"
}
kc() { :; }
r_drain() { SECONDS=0; echo "0 drain" >>"$out/did"; }
r_sh() {
  case $1 in
  *fault-hits.log*) ((t >= held)) ;;
  *release-drain-before-close*) echo "$t release the drain" >>"$out/did"; echo "1 released drain/before-close" ;;
  *) echo "$t release the deletes" >>"$out/did"; echo "2 released deletes" ;;
  esac
}
await() { echo "$t await $2" >>"$out/did"; }
: >"$out/gate-live.txt"
ng11_drain`
	for _, tc := range []struct {
		name              string
		first, last, held int  // Kamailio's first and last ping, and when the drain is held
		answers           bool // R answers the executor's pings
		release           int  // 0: the driver fails
	}{
		{"held during the pings", 2, 20, 12, false, 24},
		{"held before the first ping", 5, 23, 3, false, 27},
		{"held after the pings", 2, 20, 30, false, 30},
		{"never held", 2, 20, 1000, false, 0},
		{"no ping of Kamailio's", 1000, 1000, 3, false, 6},
		{"R answers the executor", 2, 20, 12, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			cmd := exec.Command("bash", "-c", script, "ng11drain", repo, out, strconv.Itoa(tc.first), strconv.Itoa(tc.last), strconv.Itoa(tc.held), strconv.FormatBool(tc.answers))
			cmd.Env = append(os.Environ(), "GATEFAULT_CASE=NG11", "GATEFAULT_VARIANT=tombstone")
			b, err := cmd.CombinedOutput()
			did, hold := "0 drain\n", ""
			if tc.release == 0 {
				if err == nil || !strings.Contains(string(b), "R's drain was not held after the pings within 30 s") {
					t.Errorf("ng11_drain: %v\n%s", err, b)
				}
			} else {
				if err != nil {
					t.Fatalf("ng11_drain: %v\n%s", err, b)
				}
				did += fmt.Sprintf("%[1]d release the drain\n%[1]d await the close of R's admission\n%[1]d release the deletes\n", tc.release)
				hold = "1 released drain/before-close\n2 released deletes\n"
			}
			for name, want := range map[string]string{"did": did, "hold.log": hold} {
				b, err := os.ReadFile(filepath.Join(out, name))
				if string(b) != want { // hold.log is missing when the driver fails
					t.Errorf("%s = %q, %v; want %q", name, b, err, want)
				}
			}
		})
	}
}

// NG11 has no unarmed control: a FAIL of one would not end the driver with
// an error.
func TestNG11Unarmed(t *testing.T) {
	cmd := exec.Command("bash", filepath.Join("..", "gatefault.sh"), t.TempDir())
	cmd.Env = append(os.Environ(), "GATEFAULT_CASE=NG11", "GATEFAULT_VARIANT=delete-delay", "GATEFAULT_ARM=0")
	b, err := cmd.CombinedOutput()
	if want := "gatefault.sh: NG11 has no unarmed control\n"; cmd.ProcessState.ExitCode() != 2 || string(b) != want {
		t.Errorf("exit %v, %q; want 2, %q", err, b, want)
	}
}
