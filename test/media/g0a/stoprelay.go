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

package g0a

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// StopID names the stop of relay-1, pauseID its pause.
const StopID, pauseID = "stop", "pause"

// procRoot is where a run reads relay-1's /proc files; a variable for tests.
var procRoot = "/proc"

// watch is pidwatch watching relay-1's rtpengine, on the host.
type watch struct {
	cmd    *exec.Cmd
	out    *bufio.Reader
	lines  string // what it printed so far
	stderr bytes.Buffer
	target runjson.Target
}

// stopRelayDeps is d for a stop of relay-1 in c: ua-c calls ua-d through
// relay-2 beside c, relay-1 is pinned in c's UAs, and pidwatch, at that
// host path, watches it.
func stopRelayDeps(d deps, c Call, pidwatch string) deps {
	d.beside, d.pin, d.nft, d.pidwatch = &Call{"ua-c", "ua-d", c.Duration}, true, true, pidwatch
	return d
}

// runStopRelay runs call c as RunM01 does, with d from stopRelayDeps, and
// stops relay-1 stop after the connect, then runs then, if set; 0 sends
// no stop.
func runStopRelay(ctx context.Context, d deps, dir, runID string, c Call, stop time.Duration, then func(context.Context, *runner) error) (Session, error) {
	t := topology.G0a()
	calleeArgs, _ := CalleeArgs(t, c)
	callerArgs, _ := CallerArgs(t, c)
	var ts []Timed
	if d.pauseAt > 0 {
		ts = append(ts, Timed{d.pauseAt, pauseID, "pause", ""})
	}
	if stop > 0 {
		ts = append(ts, Timed{stop, StopID, "stop-relay", ""})
	}
	ts = withQuery(d, ts)
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		return r.call(ctx, c, callerArgs, calleeArgs, func(ctx context.Context) error {
			err := r.block(ctx, nil, c, ts)
			if err != nil || then == nil {
				return err
			}
			return then(ctx, r)
		})
	})
}

// watched runs calls with pidwatch, at host path r.d.pidwatch, watching
// relay-1 from before them to after them, and then records the stop.
func (r *runner) watched(ctx context.Context, calls func(context.Context, *runner) error) error {
	w, err := r.watchRelay(ctx)
	if err != nil {
		return err
	}
	err = calls(ctx, r)
	// Its own context, so a canceled run still records the stop.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
	defer cancel()
	return errors.Join(err, r.endWatch(ctx, w))
}

// watchRelay starts pidwatch on relay-1 and returns once it watches.
func (r *runner) watchRelay(ctx context.Context) (*watch, error) {
	name := containerName(r.t, r.t.Relays[0].Name)
	i := slices.IndexFunc(r.rec.Setup.Containers, func(c Container) bool { return c.Name == name })
	st, err := r.rt.State(ctx, name)
	if err == nil && i < 0 {
		err = errors.New("the run did not start it")
	}
	w := &watch{}
	if err == nil {
		w.target, err = readTarget(st.Pid)
	}
	if err != nil {
		return nil, r.step("watch "+name, err)
	}
	sum, _, err := HashFile(r.d.pidwatch)
	if err != nil {
		return nil, r.step("hash pidwatch", err)
	}
	r.logf("pidwatch %s, sha256 %s", r.d.pidwatch, sum)
	// A readings file, so that Evidence lists it.
	polls := filepath.Join(r.dir, "injections", StopID+"-polls.readings.txt")
	args := append([]string{"-pid", strconv.Itoa(st.Pid), "-polls", polls, "--"}, r.rec.Setup.Containers[i].Argv...)
	w.cmd = exec.CommandContext(ctx, r.d.pidwatch, args...)
	w.cmd.Stderr = &w.stderr
	out, err := w.cmd.StdoutPipe()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(polls), 0o755)
	}
	if err == nil {
		err = w.cmd.Start()
	}
	if err != nil {
		return nil, r.step("start pidwatch", err)
	}
	w.out = bufio.NewReader(out)
	w.lines, err = w.out.ReadString('\n')
	if want := fmt.Sprintf("watching %d\n", st.Pid); w.lines != want {
		_, _ = io.Copy(io.Discard, w.out)
		err = errors.Join(err, w.cmd.Wait(), fmt.Errorf("pidwatch printed %q, want %q: %s", w.lines, want, w.stderr.String()))
		return nil, r.step("start pidwatch", err)
	}
	return w, r.step(fmt.Sprintf("pidwatch watching %s, pid %d", name, st.Pid), nil)
}

// readTarget reads the start time and command line of pid.
func readTarget(pid int) (runjson.Target, error) {
	t := runjson.Target{PID: pid}
	stat, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err == nil {
		t.StartTime, err = proc.StartTicks(stat)
	}
	cmdline, cerr := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	t.Cmdline = strings.ReplaceAll(strings.TrimSuffix(string(cmdline), "\x00"), "\x00", " ")
	return t, errors.Join(err, cerr)
}

// pauseLine is pauseRelay's line in g0run.log, with when the pause began.
var pauseLine = regexp.MustCompile(`(?m)^\S+ pause \S+: \[([^,]+), `)

// PauseStarted returns when the run in dir began to pause relay-1, as
// pauseRelay logged it in g0run.log, and false without that line.
func PauseStarted(dir string) (time.Time, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "g0run.log"))
	if err != nil {
		return time.Time{}, false
	}
	m := pauseLine.FindSubmatch(b)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, string(m[1]))
	return t, err == nil
}

// pauseRelay freezes relay-1 for 600 ms from the start of the pause; the
// media it holds then reaches the UAs in a burst. The run's log has the
// times read around each call.
func (r *runner) pauseRelay(ctx context.Context) error {
	name := containerName(r.t, r.t.Relays[0].Name)
	clocked := func(verb string, f func(context.Context, string) error) (time.Time, error) {
		t0 := r.d.now()
		err := f(ctx, name)
		return t0, r.step(fmt.Sprintf("%s %s: [%s, %s]", verb, name, utc(t0).Format(time.RFC3339Nano), utc(r.d.now()).Format(time.RFC3339Nano)), err)
	}
	t0, err := clocked("pause", r.rt.Pause)
	if err != nil {
		return err
	}
	r.until(t0.Add(600 * time.Millisecond))
	_, err = clocked("unpause", r.rt.Unpause)
	return err
}

// stopRelay stops relay-1; pidwatch, not podman, times its exit.
func (r *runner) stopRelay(ctx context.Context) error {
	name := containerName(r.t, r.t.Relays[0].Name)
	return r.step("stop "+name, r.rt.Stop(ctx, name, 10*time.Second))
}

// endWatch ends pidwatch, unless it ended as relay-1 exited, and records
// the stop from its last line, which goes with the rest to the readings,
// and from relay-1's exit.
func (r *runner) endWatch(ctx context.Context, w *watch) error {
	if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		r.logf("pidwatch: %v", err)
	}
	rest, err := io.ReadAll(w.out)
	w.lines += string(rest)
	err = errors.Join(err, w.cmd.Wait())
	in := PidwatchStop(w.lines, w.stderr.String(), err, hostRole(), w.target)
	// No ε_rel: the host's clock is the main timeline.
	in.EMinMain, in.EMaxMain = in.EMin, in.EMax
	if in.Observed {
		width := float64(in.EMax.Sub(*in.EMin)) / float64(time.Millisecond)
		in.WidthMs = &width
	}
	werr := os.MkdirAll(filepath.Join(r.dir, "injections"), 0o755)
	if werr == nil {
		werr = os.WriteFile(filepath.Join(r.dir, "injections", StopID+".readings.txt"), []byte(w.lines), 0o644)
	}
	werr = errors.Join(r.step("write "+string(in.Readings), werr), r.relayExit(ctx, &in))
	r.rec.Call.Injections = append(r.rec.Call.Injections, in)
	return werr
}

// PidwatchStop is the stop of relay-1 whose pidwatch, on host's clock,
// printed out and stderr and exited with err: observed, from E_min to
// E_max, once relay-1 exited; not observed, from the last time pidwatch
// saw it run, when it still ran; or not observed for what pidwatch
// printed otherwise.
func PidwatchStop(out, stderr string, err error, host string, target runjson.Target) runjson.Injection {
	in := runjson.Injection{ID: StopID, Kind: "stop-relay", Observer: "pidwatch", Host: runjson.Name(host),
		Clock: "CLOCK_REALTIME@" + host, Target: &target, Readings: StopID + "-readings"}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	f := strings.Fields(lines[len(lines)-1])
	var at []time.Time
	for _, v := range f[min(1, len(f)):] {
		ns, perr := strconv.ParseInt(v, 10, 64)
		err = errors.Join(err, perr)
		at = append(at, time.Unix(0, ns).UTC())
	}
	switch {
	case err == nil && len(f) == 3 && f[0] == "exited" && !at[0].After(at[1]):
		in.Observed, in.EMin, in.EMax = true, &at[0], &at[1]
	case err == nil && len(f) == 2 && f[0] == "running":
		in.NotObservedReason = "relay-1 still ran when pidwatch was ended"
		in.EMin = &at[0]
	default:
		in.NotObservedReason = runjson.Line(fmt.Sprintf("pidwatch printed %q (%v): %s", lines[len(lines)-1], err, stderr))
	}
	return in
}

// relayExit adds to in relay-1's exit as the runtime reports it, which
// only checks pidwatch: the died event, and State.FinishedAt, accepted
// only when valid and within the call. Both go to files beside the
// readings.
func (r *runner) relayExit(ctx context.Context, in *runjson.Injection) error {
	name := containerName(r.t, r.t.Relays[0].Name)
	st, err := r.rt.State(ctx, name)
	if err != nil {
		return r.step("state of "+name, err)
	}
	events, err := r.rt.DiedEvents(ctx, name, r.rec.Start, r.d.now())
	if err != nil {
		return r.step("died events of "+name, err)
	}
	died := events != ""
	f := &runjson.FinishedAt{Value: utc(st.FinishedAt), ExitCode: st.ExitCode, Error: runjson.Line(st.Error), StartedAt: utc(st.StartedAt)}
	// A relay still running has no FinishedAt to check.
	why := []string{"it still runs"}
	if !st.Running {
		why = nil
	}
	for _, c := range []struct {
		fails bool
		why   string
	}{
		{st.ExitCode == -1, "exit code -1: the runtime found no exit file"},
		{st.Error != "", "State.Error is set"},
		{!st.StartedAt.Before(st.FinishedAt), "StartedAt is not before FinishedAt"},
		{st.FinishedAt.Before(r.rec.Call.Connect) || r.callEnd.IsZero() || st.FinishedAt.After(r.callEnd), "FinishedAt is not in the call"},
	} {
		if c.fails && !st.Running {
			why = append(why, c.why)
		}
	}
	f.Accepted, f.Reason = len(why) == 0, strings.Join(why, "; ")
	in.FinishedAt, in.DiedEvent = f, &died
	b, err := json.Marshal(st)
	if err == nil {
		err = os.WriteFile(filepath.Join(r.dir, "injections", "relay-1-state.json"), b, 0o644)
	}
	err = errors.Join(err, os.WriteFile(filepath.Join(r.dir, "injections", "relay-1-events.txt"), []byte(events), 0o644))
	return r.step(fmt.Sprintf("exit of %s: died event %v, FinishedAt %s", name, died, cmp.Or(f.Reason, "accepted")), err)
}

// pinRelay makes relay-1 a permanent neighbor in ua's netns. Once relay-1
// stops, its neighbor entry would fail and ua drop what it sends to the
// relay before the bridge, where the capture is.
func (r *runner) pinRelay(ctx context.Context, ua string) error {
	relay := r.t.Relays[0]
	mac, err := r.rt.MAC(ctx, containerName(r.t, relay.Name), r.t.Network)
	s := containers.Spec{Name: containerName(r.t, "neigh-"+ua), Image: NftHelperImage, Labels: r.labels,
		NetnsOf: containerName(r.t, ua), CapAdd: []string{"NET_ADMIN"},
		Args: []string{"ip", "neigh", "replace", relay.IP.String(), "lladdr", mac, "nud", "permanent", "dev", "eth0"}}
	if err == nil {
		err = r.room()
	}
	if err != nil {
		return r.step("pin "+relay.Name+" in "+ua, err)
	}
	r.containers = append(r.containers, s.Name)
	r.live++
	out, err := r.rt.RunOnce(ctx, r.byID(s))
	r.live--
	if len(out) > 0 {
		r.logf("%s: %s", s.Name, out)
	}
	return r.step("pin "+relay.Name+" at "+mac+" in "+ua, err)
}
