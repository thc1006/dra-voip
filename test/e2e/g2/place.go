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
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// uaWait bounds a UA's start, as in a G0a run. endWait is how long past
// its duration a call may take to end, and ackWait how long a callee's
// call may wait for the ACK of its 200 and then for the answer to its BYE.
// goneWait replaces endWait when the callee is gone: Kamailio answers the
// caller's BYE with 408 only after 30 s.
const (
	uaWait   = 20 * time.Second
	endWait  = 30 * time.Second
	ackWait  = 40 * time.Second
	goneWait = 40 * time.Second
)

// ended waits in a UA's container until pjsua has no call. pjsua writes
// its logs through a buffer, so the wait asks its console, whose answer to
// an empty line ends with the number of calls and is flushed.
const ended = `until printf "\n" >/run/pjsua/stdin && sleep 1 && ` +
	`tail -n 4 /run/pjsua/stdout.log | grep -q "You have 0 active call"; do :; done`

// acked waits in a callee's container while its call has sent a 200 and got
// no ACK. pjsua sends a BYE 32 s after such a 200 (RFC 3261 section
// 13.3.1.4). Its console also shows each message it sends, so the last call
// list may be far from the end.
const acked = `until printf "\n" >/run/pjsua/stdin && sleep 1 && ` +
	`grep -E "^(Current call|You have 0 active call)" /run/pjsua/stdout.log | tail -n 1 | grep -qvF "[CONNECTING]"; do :; done`

// confirmed waits in a callee's container until its call got its ACK.
const confirmed = `until printf "\n" >/run/pjsua/stdin && sleep 1 && ` +
	`grep -E "^(Current call|You have 0 active call)" /run/pjsua/stdout.log | tail -n 1 | grep -qF "[CONFIRMED]"; do :; done`

// Place runs call c between the UAs of t through t's Kamailio, in G0a's
// pjsua containers. It lays out dir, absolute, as a G0a run directory,
// where each UA leaves its log and recording, and removes the containers.
// With lose, c's callee is killed once the call is up, and leaves neither.
func Place(ctx context.Context, rt *containers.Runtime, t topology.Topology, dir string, c g0a.Call, lose bool) error {
	callerArgs, calleeArgs, err := uaArgs(t, c)
	if err != nil {
		return err
	}
	if err := g0a.LayOutUAs(dir, t, c, 0, g0a.DefaultTone, rt.Name); err != nil {
		return err
	}
	a, _ := t.UA(c.Caller) // checked by uaArgs
	b, _ := t.UA(c.Callee)
	err = place(ctx, c, uaRun{rt, g0a.UASpec(t, dir, nil, a, callerArgs)}, uaRun{rt, g0a.UASpec(t, dir, nil, b, calleeArgs)}, lose)
	return errors.Join(refused(dir, c.Caller), err)
}

// PlaceLab runs call c as Place does, with each UA in podman on its VM of
// l under run runID, and pulls the UAs' outputs into dir.
func PlaceLab(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, t topology.Topology, dir, runID string, c g0a.Call) error {
	callerArgs, calleeArgs, err := uaArgs(t, c)
	if err != nil {
		return err
	}
	if err := g0a.LayOutUAs(dir, t, c, 0, g0a.DefaultTone, "podman"); err != nil {
		return err
	}
	if _, err := pushUAs(ctx, e, s, l, dir, runID, c); err != nil {
		return err
	}
	on := func(name string, args []string) (uaRun, error) {
		vm, err := l.HostOf(name)
		u, _ := t.UA(name)
		return uaRun{labRuntime(e, s, vm.Mgmt), g0b.UASpec(t, u, runID, args)}, err
	}
	caller, err := on(c.Caller, callerArgs)
	callee, eerr := on(c.Callee, calleeArgs)
	if err := errors.Join(err, eerr); err != nil {
		return err
	}
	err = place(ctx, c, caller, callee, false)
	_, perr := pullOutputs(ctx, e, s, l, dir, runID, c)
	return errors.Join(refused(dir, c.Caller), err, perr)
}

// PlaceLab's steps on the lab; tests replace them.
var (
	pushUAs     = g0b.PushUAInputs
	labRuntime  = g0b.RemoteRuntime
	pullOutputs = g0b.PullOutputs
)

// uaRun is a UA's container and the runtime that runs it.
type uaRun struct {
	rt   *containers.Runtime
	spec containers.Spec
}

func uaArgs(t topology.Topology, c g0a.Call) (caller, callee []string, err error) {
	if callee, err = g0a.CalleeArgs(t, c); err != nil {
		return nil, nil, err
	}
	caller, err = g0a.CallerArgs(t, c)
	return caller, callee, err
}

// place starts callee, then caller, waits for the call to end on both
// sides, quits both and removes their containers. With lose it kills callee
// in the call.
func place(ctx context.Context, c g0a.Call, caller, callee uaRun, lose bool) (err error) {
	var started []uaRun
	defer func() {
		for _, u := range started {
			err = errors.Join(err, u.rt.Remove(context.WithoutCancel(ctx), u.spec.Name))
		}
	}()
	// The callee first, so that it answers the caller's INVITE.
	for _, u := range []uaRun{callee, caller} {
		// Recorded first: a start that fails may leave the container.
		started = append(started, u)
		if err := u.rt.Start(ctx, u.spec); err != nil {
			return err
		}
		if err := g0a.WaitUA(ctx, u.rt, u.spec.Name, uaWait); err != nil {
			return err
		}
	}
	if lose {
		limit := strconv.Itoa(int(ackWait.Seconds()))
		if err := callee.rt.Exec(ctx, callee.spec.Name, "timeout", limit, "sh", "-c", confirmed); err != nil {
			return errors.Join(fmt.Errorf("%s's call was not up within %s s: %w", c.Callee, limit, err), quit(ctx, caller))
		}
		if err := callee.rt.Stop(ctx, callee.spec.Name, 0); err != nil {
			return err
		}
		return errors.Join(hungUp(ctx, c, caller, c.Duration+goneWait), quit(ctx, caller))
	}
	werr := hungUp(ctx, c, caller, c.Duration+endWait)
	// Before the caller quits, as it answers the callee's BYE.
	limit := strconv.Itoa(int(ackWait.Seconds()))
	aerr := callee.rt.Exec(ctx, callee.spec.Name, "timeout", limit, "sh", "-c", acked)
	if aerr != nil {
		aerr = fmt.Errorf("%s's call got no ACK and did not end within %s s: %w", c.Callee, limit, aerr)
	}
	return errors.Join(werr, aerr, quit(ctx, caller), quit(ctx, callee))
}

// hungUp waits until c has ended at its caller, for d at most.
func hungUp(ctx context.Context, c g0a.Call, caller uaRun, d time.Duration) error {
	limit := strconv.Itoa(int(d.Seconds()))
	if err := caller.rt.Exec(ctx, caller.spec.Name, "timeout", limit, "sh", "-c", ended); err != nil {
		return fmt.Errorf("%s's call did not end within %s s: %w", c.Caller, limit, err)
	}
	return nil
}

// quit quits u, which copies its log and recording out only then.
func quit(ctx context.Context, u uaRun) error {
	code, err := g0a.QuitUA(ctx, u.rt, u.spec.Name)
	if err == nil && code != 0 {
		err = fmt.Errorf("%s exited with %d, want 0", u.spec.Name, code)
	}
	return err
}

// refused returns an error if the log that caller left in dir shows a
// final response to its INVITE that is no 200.
func refused(dir, caller string) error {
	log, err := os.ReadFile(filepath.Join(dir, caller, "out/pjsua.log"))
	if err != nil {
		return nil // Path reports a missing log
	}
	ms, err := messages(bytes.NewReader(log), time.Now())
	if err != nil {
		return nil
	}
	invite, err := first(ms, "", func(m message) bool { return m.sent && m.IsRequest && m.Method == "INVITE" })
	if err != nil {
		return nil
	}
	for _, m := range ms {
		if !m.sent && m.CallID == invite.CallID && m.CSeqMethod == "INVITE" && m.Status >= 300 {
			return fmt.Errorf("%s's INVITE was refused with %d", caller, m.Status)
		}
	}
	return nil
}
