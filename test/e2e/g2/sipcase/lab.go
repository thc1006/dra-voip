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

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	e2ekind "github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labPush lays out the UAs of calls in dir as a G0a run, puts the sipua
// binary bin and each UA's script, if scripts has one, in its in
// directory, and pushes them to the UAs' VMs of l for run runID. Then it
// makes the run's triggers directory on each of those VMs.
func labPush(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, t topology.Topology, dir, runID string, calls []g0a.Call, bin []byte, scripts map[string][]byte) error {
	var uas []string
	for _, c := range calls {
		// The play file is pjsua's; the push checks that the UAs' user reads it.
		if err := g0a.LayOutUAs(dir, t, c, 0, g0a.DefaultTone, "podman"); err != nil {
			return err
		}
		uas = append(uas, c.Caller, c.Callee)
	}
	for _, ua := range uas {
		in := filepath.Join(dir, ua, "in")
		if err := os.WriteFile(filepath.Join(in, "sipua"), bin, 0o755); err != nil {
			return err
		}
		if b, ok := scripts[ua]; ok {
			if err := os.WriteFile(filepath.Join(in, "script.json"), b, 0o644); err != nil {
				return err
			}
		}
	}
	if _, err := pushUAs(ctx, e, s, l, dir, runID, calls...); err != nil {
		return err
	}
	vms, err := labVMs(l, uas)
	if err != nil {
		return err
	}
	for _, vm := range vms {
		argv, err := s.Argv(vm.Mgmt, []string{"mkdir", "--", labTriggers(runID)})
		if err == nil {
			_, _, err = e(ctx, argv, nil)
		}
		if err != nil {
			return fmt.Errorf("making the triggers directory of run %s on %s: %w", runID, vm.Name, err)
		}
	}
	return nil
}

// labVMs returns the VMs of l that run uas, each once, in the order of
// their first UA.
func labVMs(l lab.Lab, uas []string) ([]lab.VM, error) {
	var vms []lab.VM
	for _, ua := range uas {
		vm, err := l.HostOf(ua)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(vms, func(v lab.VM) bool { return v.Name == vm.Name }) {
			vms = append(vms, vm)
		}
	}
	return vms, nil
}

// labTriggers is run runID's trigger directory on a UA VM.
func labTriggers(runID string) string { return path.Join(g0b.RunsDir, runID, "triggers") }

// labSpec is ua's container on its VM for run runID: G0b's UA container,
// running sipua as on kind under G0b's SCHED_FIFO priority, with the run's
// triggers directory as /triggers, read only.
func labSpec(t topology.Topology, ua topology.UA, runID string, script bool) containers.Spec {
	s := g0b.UASpec(t, ua, runID, nil)
	s.Args = append([]string{"chrt", "-f", strconv.Itoa(g0b.MediaPriority)}, sipuaArgs(t, ua, script)...)
	s.Mounts = append(s.Mounts, containers.Mount{Host: labTriggers(runID), Container: "/triggers", ReadOnly: true})
	return s
}

// labRun runs the UAs of calls, pushed by labPush for run runID, on their
// VMs of l: each callee, then each caller once its callee has bound its
// SIP socket. The UAs in scripted get their script. It stops a UA that
// has not exited within limit of the wait for it, pulls every UA's
// outputs into dir, also after a UA failed, and removes the containers.
// It starts nothing on a VM that has a container of a G0b run or of
// another lab run, running or not; the caller holds the lab lock, so no
// other lab run starts one meanwhile.
func labRun(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, t topology.Topology, dir, runID string, calls []g0a.Call, scripted []string, limit time.Duration) (err error) {
	var callees, callers []string
	for _, c := range calls {
		callees, callers = append(callees, c.Callee), append(callers, c.Caller)
	}
	vms, err := labVMs(l, slices.Concat(callees, callers))
	if err != nil {
		return err
	}
	for _, vm := range vms {
		left, _, err := g0b.RemoteRuntime(e, s, vm.Mgmt).Owned(ctx, "io.dravoip.tool=g0run")
		if err == nil && len(left) > 0 {
			err = fmt.Errorf("it has the containers %q", left)
		}
		if err != nil {
			return fmt.Errorf("run %s cannot start on %s: %w", runID, vm.Name, err)
		}
	}
	type labUA struct {
		rt   *containers.Runtime
		spec containers.Spec
	}
	var started []labUA
	// end runs op, a stop or a removal, on u's container if it is this
	// run's: a start may have found the name taken.
	end := func(u labUA, op func(context.Context, string) error) error {
		ctx := context.WithoutCancel(ctx)
		run, err := u.rt.Label(ctx, u.spec.Name, "io.dravoip.run")
		if err == nil && run != runID {
			err = fmt.Errorf("%s is of run %q, not %s", u.spec.Name, run, runID)
		}
		if err != nil {
			return err
		}
		return op(ctx, u.spec.Name)
	}
	stop := func(u labUA) error {
		return end(u, func(ctx context.Context, name string) error { return u.rt.Stop(ctx, name, stopWait) })
	}
	defer func() {
		for _, u := range started {
			err = errors.Join(err, end(u, u.rt.Remove))
		}
	}()
	start := func(name string) error {
		ua, err := t.UA(name)
		if err != nil {
			return err
		}
		vm, err := l.HostOf(name)
		if err != nil {
			return err
		}
		u := labUA{g0b.RemoteRuntime(e, s, vm.Mgmt), labSpec(t, ua, runID, slices.Contains(scripted, name))}
		// Recorded first: a start that fails may leave the container.
		started = append(started, u)
		return u.rt.Start(ctx, u.spec)
	}
	err = func() error {
		for _, ua := range callees {
			if err := start(ua); err != nil {
				return err
			}
		}
		for _, c := range calls {
			if err := labBound(ctx, e, s, l, t, runID, c.Callee, limit); err != nil {
				return err
			}
			if err := start(c.Caller); err != nil {
				return err
			}
		}
		return nil
	}()
	errs := []error{err}
	// Callers first: a callee takes its caller's BYE.
	for _, u := range slices.Backward(started) {
		if err != nil {
			errs = append(errs, stop(u))
			continue
		}
		wctx, cancel := context.WithTimeout(ctx, limit)
		code, werr := u.rt.Wait(wctx, u.spec.Name)
		cancel()
		switch {
		case werr != nil:
			if errors.Is(wctx.Err(), context.DeadlineExceeded) {
				werr = fmt.Errorf("%s did not exit within %v: %w", u.spec.Name, limit, werr)
			}
			errs = append(errs, werr, stop(u))
		case code != 0:
			errs = append(errs, fmt.Errorf("%s exited with %d", u.spec.Name, code))
		}
	}
	_, perr := pullOutputs(context.WithoutCancel(ctx), e, s, l, dir, runID, calls...)
	return errors.Join(append(errs, perr)...)
}

// labBound waits up to limit for ua of run runID to bind its SIP socket,
// which sipua shows by creating sip.log, or to exit without.
func labBound(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, t topology.Topology, runID, ua string, limit time.Duration) error {
	vm, err := l.HostOf(ua)
	if err != nil {
		return err
	}
	log := path.Join(g0b.RunsDir, runID, ua, "out/sip.log")
	rt := g0b.RemoteRuntime(e, s, vm.Mgmt)
	var serr error
	var exited bool
	_, ok := e2ekind.WaitFor(limit, func() bool {
		// The state first: a UA that has exited writes no sip.log after. A
		// state that cannot be read is read again.
		state, _ := g0b.QueryUA(ctx, rt, t.Network+"-"+ua, runID)
		_, serr = fs.Stat(s.FS(ctx, e, vm.Mgmt), log[1:])
		unbound := errors.Is(serr, fs.ErrNotExist)
		exited = unbound && state == g0b.UAExited
		return exited || !unbound
	})
	switch {
	case exited:
		return fmt.Errorf("%s exited before it bound its SIP socket: no %s on %s", ua, log, vm.Name)
	case !ok:
		return fmt.Errorf("%s did not bind its SIP socket within %v: no %s on %s", ua, limit, log, vm.Name)
	case serr != nil:
		return fmt.Errorf("waiting for %s's sip.log: %w", ua, serr)
	}
	return nil
}

// pushUAs is labPush's push; tests replace it.
var pushUAs = g0b.PushUAInputs

// pullOutputs is labRun's pull; tests replace it.
var pullOutputs = g0b.PullOutputs
