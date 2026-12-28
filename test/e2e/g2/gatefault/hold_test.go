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
	"bytes"
	"context"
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

	"github.com/thc1006/dra-voip/internal/fault"
)

// helperRun is a hold helper that runs: its stdout is hold.log, and its
// stderr starts with its PID line, which must name ticks, its start
// ticks.
type helperRun struct {
	cmd         *exec.Cmd
	out, errOut bytes.Buffer
	ticks       string
}

// hold runs the hold helper in d for a pause at gate/offer-admitted, with
// bin first on its PATH, procs listing rtpengine as PID rp with start
// ticks ticks and a squatter on port if it is not empty, and hits the
// point. more are the helper's further arguments: MODE, LOG and the rest.
func hold(t *testing.T, d, bin string, rp int, ticks, port string, more ...string) *helperRun {
	t.Helper()
	script, err := os.ReadFile(filepath.Join("..", "gatefault-hold.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", "procs() { echo \"$RP $TICKS rtpengine\"; }\nset -- \"$D\" sb "+fault.GateOfferAdmitted+" release-x \"$PORT\" $MORE\n"+string(script))
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "D="+d, "RP="+strconv.Itoa(rp), "TICKS="+ticks, "PORT="+port, "MORE="+strings.Join(more, " "))
	r := &helperRun{cmd: cmd}
	cmd.Stdout, cmd.Stderr = &r.out, &r.errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r.ticks = startTicks(t, cmd.Process.Pid)
	if err := os.WriteFile(filepath.Join(d, "fault-hits.log"), []byte(fault.GateOfferAdmitted+" pause\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

// Without a hit the helper ends after the seconds that it is given.
func TestHoldHitLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	b, err := exec.CommandContext(ctx, "bash", filepath.Join("..", "gatefault-hold.sh"), t.TempDir(), "sb", fault.GateOfferAdmitted, "release-x",
		"", "", "", "", "", "1").Output()
	if err != nil || !strings.HasSuffix(string(b), " timeout hit\n") {
		t.Errorf("the helper wrote %q, %v; want a timeout", b, err)
	}
}

// rtpengine starts a stand-in for RTPengine and returns it and its start
// ticks; reaped says whether its exit is waited for at once.
func rtpengine(t *testing.T, reaped bool) (*exec.Cmd, string) {
	t.Helper()
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	waited := func() { _ = cmd.Wait(); close(done) }
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if !reaped {
			waited()
		}
		<-done
	})
	if reaped {
		go waited()
	}
	return cmd, startTicks(t, cmd.Process.Pid)
}

// steppedClock puts a date in bin that moves 20 ms per call, so that a
// loaded host cannot stretch the helper's waits.
func steppedClock(t *testing.T, bin string) {
	t.Helper()
	date := filepath.Join(bin, "date")
	clock := "#!/bin/sh\nread -r n <\"$0.n\"\necho $((n + 1)) >\"$0.n\"\necho $((1766300000000000000 + n * 20000000))\n"
	if err := errors.Join(os.WriteFile(date+".n", []byte("0\n"), 0o600), os.WriteFile(date, []byte(clock), 0o755)); err != nil {
		t.Fatal(err)
	}
}

// startTicks returns field 22 of /proc/pid/stat: when the process started,
// in clock ticks after boot.
func startTicks(t *testing.T, pid int) string {
	t.Helper()
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(b), ") ")
	return strings.Fields(rest)[19]
}

// wait waits for the helper and reads what it wrote to hold.log.
func (r *helperRun) wait(t *testing.T) []HoldEvent {
	t.Helper()
	if err := r.cmd.Wait(); err != nil {
		t.Fatalf("helper: %v\n%s", err, r.errOut.String())
	}
	if pid := "# pid " + strconv.Itoa(r.cmd.Process.Pid) + " " + r.ticks + "\n"; !strings.HasPrefix(r.errOut.String(), pid) {
		t.Errorf("helper's stderr %q, want it to start with %q", r.errOut.String(), pid)
	}
	f := filepath.Join(t.TempDir(), "hold.log")
	if err := os.WriteFile(f, r.out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := ReadHold(f)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The helper kills RTPengine, sees it gone and releases the point.
func TestHoldHelperKill(t *testing.T) {
	d := t.TempDir()
	rtp, ticks := rtpengine(t, true)
	h := hold(t, d, t.TempDir(), rtp.Process.Pid, ticks, "").wait(t)
	var got []string
	for _, e := range h {
		got = append(got, e.What)
	}
	pid := strconv.Itoa(rtp.Process.Pid)
	if want := []string{"hit " + fault.GateOfferAdmitted, "killed " + pid, "gone " + pid, "released " + fault.GateOfferAdmitted}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("hold.log %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(d, "release-x")); err != nil {
		t.Errorf("no release file: %v", err)
	}
}

// A PID that another process took since procs listed it is not killed.
func TestHoldHelperOtherTicks(t *testing.T) {
	rtp, ticks := rtpengine(t, true)
	n, _ := strconv.Atoi(ticks)
	h := hold(t, t.TempDir(), t.TempDir(), rtp.Process.Pid, strconv.Itoa(n+1), "").wait(t)
	if _, killed := At(h, "killed"); killed || errors.Is(syscall.Kill(rtp.Process.Pid, 0), syscall.ESRCH) {
		t.Errorf("the helper killed PID %d of other start ticks: %v", rtp.Process.Pid, h)
	}
}

// A killed RTPengine that stays in /proc, as an unreaped one does, is
// waited for 1.5 s from the hit, and then the point is released anyway.
// The timeout has the time of the next date call, 20 ms later.
func TestHoldHelperBound(t *testing.T) {
	bin := t.TempDir()
	steppedClock(t, bin)
	rtp, ticks := rtpengine(t, false)
	h := hold(t, t.TempDir(), bin, rtp.Process.Pid, ticks, "").wait(t)
	hit, ok1 := At(h, "hit "+fault.GateOfferAdmitted)
	timeout, ok2 := At(h, "timeout gone")
	released, ok3 := At(h, "released "+fault.GateOfferAdmitted)
	if !ok1 || !ok2 || !ok3 || timeout.Sub(hit) != 1520*time.Millisecond || released.Before(timeout) {
		t.Errorf("hold.log %v: want a timeout 1.52s after the hit, then the release", h)
	}
}

// On a slow node, where date takes 50 ms, a gate that writes as soon as
// the release file exists must not write before the release that
// hold.log records.
func TestHoldHelperRelease(t *testing.T) {
	d, bin := t.TempDir(), t.TempDir()
	date, err := exec.LookPath("date")
	if err != nil {
		t.Skip("no date:", err)
	}
	if err := os.WriteFile(filepath.Join(bin, "date"), []byte("#!/bin/sh\nsleep 0.05\nexec "+date+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rtp, ticks := rtpengine(t, true)
	r := hold(t, d, bin, rtp.Process.Pid, ticks, "")
	var wrote time.Time
	tick, deadline := time.NewTicker(time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for wrote.IsZero() {
		select {
		case <-deadline:
			t.Fatal("no release file within 10s")
		case <-tick.C:
			if _, err := os.Stat(filepath.Join(d, "release-x")); err == nil {
				wrote = time.Now()
			}
		}
	}
	h := r.wait(t)
	released, ok := At(h, "released "+fault.GateOfferAdmitted)
	if !ok || wrote.Before(released) {
		t.Errorf("the gate wrote at %v, before the release hold.log has at %v (%v): %v", wrote.UnixNano(), released.UnixNano(), ok, h)
	}
}

// With a squatter, the helper writes the gone file and releases once ss,
// run with PROC_ROOT=/proc, lists a listener with its pid on the port;
// without the pid it waits out its 1.5 s and releases anyway.
func TestHoldHelperSquatter(t *testing.T) {
	for _, tc := range []struct {
		name, listing string
		want          []string
	}{
		{"listening", `LISTEN 0 16 127.0.0.1:2223 0.0.0.0:* users:(("perl",pid=99,fd=3))`, []string{"listening"}},
		{"no pid", "LISTEN 0 16 127.0.0.1:2223 0.0.0.0:*", []string{"timeout listening"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, bin := t.TempDir(), t.TempDir()
			steppedClock(t, bin)
			ss := "#!/bin/sh\n[ \"$PROC_ROOT $*\" = '/proc -Htlnp sport = :2223' ] && [ -e " + filepath.Join(d, "gone") + " ] && echo '" + tc.listing + "'\n"
			if err := os.WriteFile(filepath.Join(bin, "ss"), []byte(ss), 0o755); err != nil {
				t.Fatal(err)
			}
			rtp, ticks := rtpengine(t, true)
			h := hold(t, d, bin, rtp.Process.Pid, ticks, "2223").wait(t)
			var got []string
			for _, e := range h {
				got = append(got, e.What)
			}
			pid := strconv.Itoa(rtp.Process.Pid)
			want := append([]string{"hit " + fault.GateOfferAdmitted, "killed " + pid, "gone " + pid}, tc.want...)
			if want = append(want, "released "+fault.GateOfferAdmitted); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("hold.log %q, want %q", got, want)
			}
			hit, _ := At(h, "hit "+fault.GateOfferAdmitted)
			if timeout, ok := At(h, "timeout listening"); ok && timeout.Sub(hit) != 1520*time.Millisecond {
				t.Errorf("timeout listening %v after the hit, want 1.52s", timeout.Sub(hit))
			}
			if _, err := os.Stat(filepath.Join(d, "ss-backend-squat.txt")); err != nil {
				t.Errorf("no ss listing kept: %v", err)
			}
		})
	}
}

// In MODE squat the helper kills nothing: it writes the squat file and
// releases once ss lists a socket with a pid on the port that does not
// listen, or after 1.5 s.
func TestHoldHelperSquat(t *testing.T) {
	for _, tc := range []struct {
		name, listing, want string
	}{
		{"squatting", `ESTAB 0 0 127.0.0.1:2223 127.0.0.1:2299 users:(("perl",pid=99,fd=3))`, "squatting"},
		{"no pid", "ESTAB 0 0 127.0.0.1:2223 127.0.0.1:2299", "timeout squatting"},
		{"listener", `LISTEN 0 5 127.0.0.1:2223 0.0.0.0:* users:(("rtpengine",pid=98,fd=5))`, "timeout squatting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, bin := t.TempDir(), t.TempDir()
			steppedClock(t, bin)
			ss := "#!/bin/sh\n[ \"$*\" = '-Htanp sport = :2223' ] && [ -e " + filepath.Join(d, "squat") + " ] && echo '" + tc.listing + "'\n"
			if err := os.WriteFile(filepath.Join(bin, "ss"), []byte(ss), 0o755); err != nil {
				t.Fatal(err)
			}
			rtp, ticks := rtpengine(t, true)
			h := hold(t, d, bin, rtp.Process.Pid, ticks, "2223", "squat").wait(t)
			var got []string
			for _, e := range h {
				got = append(got, e.What)
			}
			if want := []string{"hit " + fault.GateOfferAdmitted, tc.want, "released " + fault.GateOfferAdmitted}; strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("hold.log %q, want %q", got, want)
			}
			hit, _ := At(h, "hit "+fault.GateOfferAdmitted)
			if timeout, ok := At(h, "timeout squatting"); ok && timeout.Sub(hit) != 1520*time.Millisecond {
				t.Errorf("timeout squatting %v after the hit, want 1.52s", timeout.Sub(hit))
			}
			if err := rtp.Process.Signal(syscall.Signal(0)); err != nil {
				t.Errorf("RTPengine: %v, want it running", err)
			}
			if _, err := os.Stat(filepath.Join(d, "ss-backend-squat.txt")); err != nil {
				t.Errorf("no ss listing kept: %v", err)
			}
		})
	}
}

// In MODE drain the helper kills nothing and releases the point once R's
// log shows admission closed, which the drain brings.
func TestHoldHelperDrain(t *testing.T) {
	d := t.TempDir()
	log := filepath.Join(d, "0.log")
	rtp, ticks := rtpengine(t, true)
	r := hold(t, d, t.TempDir(), rtp.Process.Pid, ticks, "", "drain", log)
	wrote := make(chan time.Time, 1)
	time.AfterFunc(200*time.Millisecond, func() {
		wrote <- time.Now()
		_ = os.WriteFile(log, []byte(`2026-12-21T06:30:27.599Z stdout F time=x level=INFO msg="admission closed" epoch=e sent=2 waited=1µs`+"\n"), 0o600)
	})
	h := r.wait(t)
	var got []string
	for _, e := range h {
		got = append(got, e.What)
	}
	if want := []string{"hit " + fault.GateOfferAdmitted, "released " + fault.GateOfferAdmitted}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("hold.log %q, want %q", got, want)
	}
	closed := <-wrote
	if released, _ := At(h, "released "+fault.GateOfferAdmitted); released.Before(closed) {
		t.Errorf("released %v before the log showed admission closed", closed.Sub(released))
	}
	if errors.Is(syscall.Kill(rtp.Process.Pid, 0), syscall.ESRCH) {
		t.Error("the helper killed RTPengine in MODE drain")
	}
}

// In MODE race the helper waits for both hits, releases the first, waits
// for drain requested in R's log and 50 ms more, and releases the second.
// Without drain requested it logs a timeout 300 ms after the second hit
// and still releases the second 50 ms later.
func TestHoldHelperRace(t *testing.T) {
	for _, requested := range []bool{true, false} {
		t.Run(fmt.Sprintf("drain requested %v", requested), func(t *testing.T) {
			d := t.TempDir()
			log := filepath.Join(d, "0.log")
			rtp, ticks := rtpengine(t, true)
			bin := t.TempDir()
			if !requested {
				steppedClock(t, bin)
			}
			r := hold(t, d, bin, rtp.Process.Pid, ticks, "", "race", log, fault.GateRequestRead, "release-y")
			hits, err := os.OpenFile(filepath.Join(d, "fault-hits.log"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			early := make(chan bool, 1)
			time.AfterFunc(100*time.Millisecond, func() {
				_, err := os.Stat(filepath.Join(d, "release-x"))
				early <- err == nil
				_, _ = hits.WriteString(fault.GateRequestRead + " pause\n")
			})
			tick, deadline := time.NewTicker(time.Millisecond), time.After(10*time.Second)
			defer tick.Stop()
			for released := false; !released; {
				select {
				case <-deadline:
					t.Fatal("the first point was not released within 10s")
				case <-tick.C:
					if _, err := os.Stat(filepath.Join(d, "release-x")); err == nil {
						released = true
					}
				}
			}
			if <-early {
				t.Error("the first point was released before the second hit")
			}
			if requested {
				// The drain is requested after the first release, as R logs it.
				_ = os.WriteFile(log, []byte(`2026-12-21T06:30:27.599Z stdout F time=x level=INFO msg="drain requested" epoch=e`+"\n"), 0o600)
			}
			h := r.wait(t)
			_ = hits.Close()
			var got []string
			for _, e := range h {
				got = append(got, e.What)
			}
			want := []string{"hit " + fault.GateOfferAdmitted, "hit " + fault.GateRequestRead, "released " + fault.GateOfferAdmitted,
				"drain requested", "wait 50ms", "released " + fault.GateRequestRead}
			if !requested {
				want[3] = "timeout drain requested"
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("hold.log %q, want %q", got, want)
			}
			hit, _ := At(h, "hit "+fault.GateRequestRead)
			released, _ := At(h, "released "+fault.GateRequestRead)
			if requested {
				asked, _ := At(h, "drain requested")
				if released.Sub(asked) < 50*time.Millisecond {
					t.Errorf("second release %v after drain requested, want at least 50ms", released.Sub(asked))
				}
			} else if timeout, _ := At(h, "timeout drain requested"); timeout.Sub(hit) != 320*time.Millisecond {
				t.Errorf("timeout %v after its hit on the helper's clock, want 320ms", timeout.Sub(hit))
			}
		})
	}
}
