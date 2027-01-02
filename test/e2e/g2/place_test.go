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

package g2

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// fakeRuntime records each podman call as its verb and container. The
// call fail fails, the container exit1 exits with 1, and the call
// cancelAt calls cancel. A call with a done context fails unrecorded,
// as podman would not run.
func fakeRuntime(calls *[]string, fail, exit1, cancelAt string, cancel func()) *containers.Runtime {
	rt := &containers.Runtime{Name: "podman"}
	rt.Cmd = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		call := args[0] + " " + args[1]
		switch {
		case args[0] == "run":
			call = "run " + args[slices.Index(args, "--name")+1]
		case args[0] == "rm":
			call = "rm " + args[2]
		case args[0] == "exec" && args[2] == "timeout" && args[len(args)-1] == acked:
			call = "acked " + args[1] + " " + args[3]
		case args[0] == "exec" && args[2] == "timeout" && args[len(args)-1] == confirmed:
			call = "confirmed " + args[1] + " " + args[3]
		case args[0] == "stop":
			call = "stop " + args[2] + " " + args[3]
		case args[0] == "exec" && args[2] == "timeout":
			call = "ended " + args[1] + " " + args[3]
		case args[0] == "exec" && strings.Contains(args[len(args)-1], "printf"):
			call = "quit " + args[1]
		}
		*calls = append(*calls, call)
		if call == cancelAt {
			cancel()
			return nil, nil, context.Canceled
		}
		switch call {
		case fail:
			return nil, nil, errors.New("failed")
		case "wait " + exit1:
			return []byte("1\n"), nil, nil
		}
		return []byte("0\n"), nil, nil
	}
	return rt
}

func TestPlace(t *testing.T) {
	top, err := CallTopology("dravoip-g2-e2e", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	a, b := "dravoip-g2-e2e-ua-a", "dravoip-g2-e2e-ua-b"
	for _, tc := range []struct {
		name  string
		lose  bool
		fail  string   // the call that fails, if any
		stop  string   // the call during which the context is canceled, if any
		exit1 string   // the container that exits with 1, if any
		log   string   // the pjsua.log ua-a leaves, if any
		want  []string // the calls, without the checks of a UA's start
		err   string   // in the error; "" for none
	}{
		{name: "call", want: []string{"run " + b, "run " + a, "ended " + a + " 50", "acked " + b + " 40", "quit " + a, "wait " + a, "quit " + b, "wait " + b, "rm " + b, "rm " + a}},
		{name: "callee does not start", fail: "run " + b, want: []string{"run " + b, "rm " + b}, err: "failed"},
		{name: "call does not end", fail: "ended " + a + " 50", want: []string{"run " + b, "run " + a, "ended " + a + " 50", "acked " + b + " 40", "quit " + a, "wait " + a, "quit " + b, "wait " + b, "rm " + b, "rm " + a}, err: "ua-a's call did not end within 50 s"},
		{name: "call refused", log: logged("TX", "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "2 INVITE", "10.89.0.221", 4000) + logged("RX", "SIP/2.0 488 Outside Profile", "c1", "2 INVITE", "", 0),
			want: []string{"run " + b, "run " + a, "ended " + a + " 50", "acked " + b + " 40", "quit " + a, "wait " + a, "quit " + b, "wait " + b, "rm " + b, "rm " + a}, err: "ua-a's INVITE was refused with 488"},
		{name: "canceled during the call", stop: "ended " + a + " 50", want: []string{"run " + b, "run " + a, "ended " + a + " 50", "rm " + b, "rm " + a}, err: "context canceled"},
		{name: "BYE answered 481", log: logged("TX", "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "2 INVITE", "10.89.0.221", 4000) +
			logged("RX", "SIP/2.0 200 OK", "c1", "2 INVITE", "10.89.0.3", 1100) + logged("RX", "SIP/2.0 481 Call Does Not Exist", "c1", "3 BYE", "", 0),
			want: []string{"run " + b, "run " + a, "ended " + a + " 50", "acked " + b + " 40", "quit " + a, "wait " + a, "quit " + b, "wait " + b, "rm " + b, "rm " + a}},
		{name: "callee gets no ACK and does not end", fail: "acked " + b + " 40", want: []string{"run " + b, "run " + a, "ended " + a + " 50", "acked " + b + " 40", "quit " + a, "wait " + a, "quit " + b, "wait " + b, "rm " + b, "rm " + a},
			err: "ua-b's call got no ACK and did not end within 40 s"},
		{name: "callee does not quit", fail: "quit " + b, want: []string{"run " + b, "run " + a, "ended " + a + " 50", "acked " + b + " 40", "quit " + a, "wait " + a, "quit " + b, "rm " + b, "rm " + a}, err: b + ": cannot send q"},
		{name: "callee exits with 1", exit1: b, want: []string{"run " + b, "run " + a, "ended " + a + " 50", "acked " + b + " 40", "quit " + a, "wait " + a, "quit " + b, "wait " + b, "rm " + b, "rm " + a}, err: b + " exited with 1, want 0"},
		{name: "callee lost", lose: true, want: []string{"run " + b, "run " + a, "confirmed " + b + " 40", "stop 0 " + b, "ended " + a + " 60", "quit " + a, "wait " + a, "rm " + b, "rm " + a}},
		{name: "callee to lose has no call", lose: true, fail: "confirmed " + b + " 40", want: []string{"run " + b, "run " + a, "confirmed " + b + " 40", "quit " + a, "wait " + a, "rm " + b, "rm " + a},
			err: "ua-b's call was not up within 40 s"},
		{name: "callee does not stop", lose: true, fail: "stop 0 " + b, want: []string{"run " + b, "run " + a, "confirmed " + b + " 40", "stop 0 " + b, "rm " + b, "rm " + a}, err: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			dir := t.TempDir()
			if tc.log != "" {
				if err := os.MkdirAll(filepath.Join(dir, "ua-a/out"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "ua-a/out/pjsua.log"), []byte(tc.log), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := Place(ctx, fakeRuntime(&calls, tc.fail, tc.exit1, tc.stop, cancel), top, dir, c, tc.lose)
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("Place() = %v, want %q", err, tc.err)
			}
			got := slices.DeleteFunc(calls, func(s string) bool { return strings.HasPrefix(s, "exec ") })
			if !slices.Equal(got, tc.want) {
				t.Errorf("Place() ran %q, want %q", got, tc.want)
			}
			for _, ua := range []string{"ua-a", "ua-b"} {
				if _, err := os.Stat(filepath.Join(dir, ua, "in/tone.wav")); err != nil {
					t.Errorf("Place() left no play file for %s: %v", ua, err)
				}
			}
		})
	}
}

// For an empty line pjsua's console prints its menu, here only the menu's
// end, and then its calls. It also shows the messages pjsua sends.
func TestConsoleWaits(t *testing.T) {
	const menu = "|  sleep MS     echo [0|1|txt]  |\n+=====+\n"
	connecting := menu + "You have 1 active call\nCurrent call id=0 to <sip:ua-a@10.89.0.221> [CONNECTING]\n>>> "
	up := menu + "You have 1 active call\nCurrent call id=0 to <sip:ua-a@10.89.0.221> [CONFIRMED]\n>>> "
	const resent = "14:00:57.022  pjsua_core.c  .TX 1058 bytes Response msg 200/INVITE/cseq=2\nSIP/2.0 200 OK\nCSeq: 2 INVITE\nContent-Length: 0\n\n\n--end msg--\n"
	for _, tc := range []struct {
		name   string
		script string
		before string // the console at first
		after  string // the console after the first question, if it changes
		waits  bool   // until it is killed
	}{
		{name: "the call ended", script: acked, before: connecting + menu + "You have 0 active call\n>>> "},
		{name: "the call goes on", script: acked, before: up},
		{name: "no ACK", script: acked, before: connecting, waits: true},
		{name: "no ACK, and the 200 sent again", script: acked, before: connecting + resent, waits: true},
		{name: "no call list yet", script: acked, before: resent, waits: true},
		{name: "no ACK, then ended", script: acked, before: connecting, after: connecting + menu + "You have 0 active call\n>>> "},
		{name: "up", script: confirmed, before: connecting, after: connecting + up},
		{name: "not up yet", script: confirmed, before: connecting, waits: true},
		{name: "up no more", script: confirmed, before: up + menu + "You have 0 active call\n>>> ", waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, s string) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write("stdout.log", tc.before)
			// The console changes during the second sleep.
			write("sleep", `#!/bin/sh
echo >>"$RUN/slept"
[ "$(wc -l <"$RUN/slept")" -lt 2 ] || [ ! -e "$RUN/after" ] || cp "$RUN/after" "$RUN/stdout.log"
exec /bin/sleep 0.05
`)
			if tc.after != "" {
				write("after", tc.after)
			}
			cmd := exec.CommandContext(t.Context(), "timeout", "2", "sh", "-c", strings.ReplaceAll(tc.script, "/run/pjsua", dir))
			cmd.Env = append(os.Environ(), "RUN="+dir, "PATH="+dir+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if waited := cmd.ProcessState.ExitCode() == 124; waited != tc.waits || !tc.waits && err != nil {
				t.Errorf("the wait: %v, output %q, want it to wait on: %v", err, out, tc.waits)
			}
		})
	}
}

func TestPlaceChecksTheCall(t *testing.T) {
	top, err := CallTopology("dravoip-g2-e2e", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	err = Place(t.Context(), fakeRuntime(&calls, "", "", "", nil), top, t.TempDir(), g0a.Call{Caller: "ua-a", Callee: "ua-c", Duration: 20 * time.Second}, false)
	if err == nil || len(calls) != 0 {
		t.Errorf("Place() of a call to ua-c = %v after %q, want an error and no container", err, calls)
	}
}

func TestPlaceLab(t *testing.T) {
	key := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := lab.SSH{User: "dravoip", Key: key, KnownHosts: key}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	a, b := "dravoip-g0b-ua-a", "dravoip-g0b-ua-b"
	refusal := logged("TX", "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "c1", "2 INVITE", "10.77.0.21", 4000) +
		logged("RX", "SIP/2.0 488 Outside Profile", "c1", "2 INVITE", "", 0)
	for _, tc := range []struct {
		name      string
		pushFails bool
		pullFails bool
		fail      string // the podman call that fails, if any
		log       string // the pjsua.log the pull brings ua-a, if any
		want      []string
		err       string // in the error; "" for none
	}{
		{name: "call", want: []string{"push", "10.78.0.22 run " + b, "10.78.0.21 run " + a, "10.78.0.21 ended " + a + " 50",
			"10.78.0.22 acked " + b + " 40", "10.78.0.21 quit " + a, "10.78.0.21 wait " + a, "10.78.0.22 quit " + b, "10.78.0.22 wait " + b,
			"10.78.0.22 rm " + b, "10.78.0.21 rm " + a, "pull"}},
		{name: "push fails", pushFails: true, want: []string{"push"}, err: "no push"},
		{name: "call does not end", fail: "ended " + a + " 50", want: []string{"push", "10.78.0.22 run " + b, "10.78.0.21 run " + a,
			"10.78.0.21 ended " + a + " 50", "10.78.0.22 acked " + b + " 40", "10.78.0.21 quit " + a, "10.78.0.21 wait " + a, "10.78.0.22 quit " + b, "10.78.0.22 wait " + b,
			"10.78.0.22 rm " + b, "10.78.0.21 rm " + a, "pull"}, err: "ua-a's call did not end"},
		{name: "pull fails", pullFails: true, want: []string{"push", "10.78.0.22 run " + b, "10.78.0.21 run " + a, "10.78.0.21 ended " + a + " 50",
			"10.78.0.22 acked " + b + " 40", "10.78.0.21 quit " + a, "10.78.0.21 wait " + a, "10.78.0.22 quit " + b, "10.78.0.22 wait " + b,
			"10.78.0.22 rm " + b, "10.78.0.21 rm " + a, "pull"}, err: "no pull"},
		{name: "refused, seen in the pulled log", log: refusal, want: []string{"push", "10.78.0.22 run " + b, "10.78.0.21 run " + a,
			"10.78.0.21 ended " + a + " 50", "10.78.0.22 acked " + b + " 40", "10.78.0.21 quit " + a, "10.78.0.21 wait " + a, "10.78.0.22 quit " + b, "10.78.0.22 wait " + b,
			"10.78.0.22 rm " + b, "10.78.0.21 rm " + a, "pull"}, err: "ua-a's INVITE was refused with 488"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			push, rt, pull := pushUAs, labRuntime, pullOutputs
			t.Cleanup(func() { pushUAs, labRuntime, pullOutputs = push, rt, pull })
			pushUAs = func(context.Context, lab.Exec, lab.SSH, lab.Lab, string, string, ...g0a.Call) (map[string]lab.Manifest, error) {
				calls = append(calls, "push")
				if tc.pushFails {
					return nil, errors.New("no push")
				}
				return nil, nil
			}
			labRuntime = func(_ lab.Exec, _ lab.SSH, host netip.Addr) *containers.Runtime {
				var own []string
				r := fakeRuntime(&own, tc.fail, "", "", nil)
				cmd := r.Cmd
				r.Cmd = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
					out, stderr, err := cmd(ctx, args...)
					if call := own[len(own)-1]; !strings.HasPrefix(call, "exec ") {
						calls = append(calls, host.String()+" "+call)
					}
					return out, stderr, err
				}
				return r
			}
			dir := filepath.Join(t.TempDir(), "run")
			pullOutputs = func(_ context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, d, _ string, _ ...g0a.Call) (map[string]lab.Manifest, error) {
				calls = append(calls, "pull")
				if tc.pullFails {
					return nil, errors.New("no pull")
				}
				if tc.log != "" {
					return nil, os.WriteFile(filepath.Join(d, "ua-a/out/pjsua.log"), []byte(tc.log), 0o644)
				}
				return nil, nil
			}
			err := PlaceLab(t.Context(), nil, s, lab.G0b(), topology.G0b(), dir, "20261216T180000Z-0a0b", c)
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("PlaceLab() = %v, want %q", err, tc.err)
			}
			if !slices.Equal(calls, tc.want) {
				t.Errorf("PlaceLab() ran\n%q\nwant\n%q", calls, tc.want)
			}
		})
	}
}
