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

package g0b

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Pair is a pjsua call on the lab outside a G0b run, which has no gate
// and no verdict: its caller hangs up after Duration, and its callee
// keeps sending until Hold unless a BYE reaches it.
type Pair struct {
	g0a.Call
	Hold time.Duration
	// VAD turns the UAs' VAD on, and their play files go silent after
	// Talk.
	VAD   bool
	Talk  time.Duration
	Later *LaterCalls
}

// LaterCalls are calls placed one after another once a Pair's caller has
// hung up, until Done, given the bridge's capture so far, or Max of them.
type LaterCalls struct {
	g0a.Call
	Max  int
	Done func(pcap string) (bool, error)
}

// calls are p's calls, the first one first.
func (p Pair) calls() []g0a.Call {
	if p.Later == nil {
		return []g0a.Call{p.Call}
	}
	return []g0a.Call{p.Call, p.Later.Call}
}

// laterWait is how long after a Pair's caller hung up the later calls
// start, so that Kamailio has relayed the BYE and deleted the call at the
// relay by then.
const laterWait = 5 * time.Second

// uas returns the UAs of p's calls for run runID on t, each callee before
// its caller.
func (p Pair) uas(t topology.Topology, runID string) ([]uaRun, error) {
	need := p.Duration
	if p.Later != nil {
		need += laterWait + time.Duration(p.Later.Max)*g0a.ReusePace(p.Later.Call)
	}
	if p.Hold < need {
		return nil, fmt.Errorf("the callee's %v is shorter than the calls' %v", p.Hold, need)
	}
	var uas []uaRun
	for _, c := range p.calls() {
		caller, _, err := uaArgs(t, c, setup{})
		if err != nil {
			return nil, err
		}
		_, callee, err := uaArgs(t, g0a.Call{Caller: c.Caller, Callee: c.Callee, Duration: p.Hold}, setup{})
		if err != nil {
			return nil, err
		}
		for _, u := range []struct {
			name string
			args []string
		}{{c.Callee, callee}, {c.Caller, caller}} {
			ua, _ := t.UA(u.name)
			if p.VAD {
				u.args = slices.DeleteFunc(u.args, func(a string) bool { return a == "--no-vad" })
			}
			uas = append(uas, uaRun{name: u.name, spec: UASpec(t, ua, runID, u.args)})
		}
	}
	return uas, nil
}

// RunPair runs p as run runID in dir, with the captures of a G0b run on
// the lab host, and ends every UA Hold after the first caller's start. It
// starts nothing on a VM that has a container of another run.
func RunPair(ctx context.Context, d Deps, dir, runID string, p Pair) (err error) {
	uas, err := p.uas(d.Topology, runID)
	if err != nil {
		return err
	}
	for _, ua := range uas {
		vm, err := d.Lab.HostOf(ua.name)
		if err != nil {
			return err
		}
		left, _, err := RemoteRuntime(d.Exec, d.SSH, vm.Mgmt).Owned(ctx, "io.dravoip.tool=g0run")
		if err == nil && len(left) > 0 {
			err = fmt.Errorf("it has the containers %q", left)
		}
		if err != nil {
			return fmt.Errorf("run %s cannot start on %s: %w", runID, vm.Name, err)
		}
	}
	if err := g0a.Prepare(dir, runID, d.Topology, p.Call, 0, "podman"); err != nil {
		return err
	}
	if p.VAD {
		if err := g0a.WriteTalk(dir, d.Topology, p.Call, 0, p.Talk); err != nil {
			return err
		}
	}
	if p.Later != nil {
		if err := g0a.LayOutUAs(dir, d.Topology, p.Later.Call, 0, g0a.DefaultTone, "podman"); err != nil {
			return err
		}
	}
	if _, err := PushUAInputs(ctx, d.Exec, d.SSH, d.Lab, dir, runID, p.calls()...); err != nil {
		return err
	}
	caps, err := StartCaptures(ctx, HostTcpdump(d.StateDir), d.host, d.Lab, dir)
	if err != nil {
		return err
	}
	started := 0
	defer func() {
		sctx, cancel := stopContext(ctx)
		defer cancel()
		err = errors.Join(err, endPair(sctx, d, uas[:started]))
		_, perr := PullOutputs(sctx, d.Exec, d.SSH, d.Lab, dir, runID, p.calls()...)
		_, cerr := caps.Stop(sctx)
		err = errors.Join(err, perr, cerr)
	}()
	want := labOps{d}.pjsuaDigest(g0a.PjsuaImage)
	start := func(uas []uaRun) error {
		for _, ua := range uas {
			vm, _ := d.Lab.HostOf(ua.name)
			// Counted first: a start that fails may leave the container.
			started++
			if err := startUA(ctx, RemoteRuntime(d.Exec, d.SSH, vm.Mgmt), dir, ua, want); err != nil {
				return err
			}
		}
		return nil
	}
	if err := start(uas[:2]); err != nil {
		return err
	}
	end := d.Mono() + p.Hold
	if p.Later != nil {
		if err := d.Sleep(ctx, p.Duration+laterWait); err != nil {
			return err
		}
		if err := start(uas[2:]); err != nil {
			return err
		}
		if err := p.Later.place(ctx, d, dir); err != nil {
			return err
		}
	}
	return d.Sleep(ctx, end-d.Mono())
}

// place has l's caller, whose arguments placed the first call, place the
// others.
func (l *LaterCalls) place(ctx context.Context, d Deps, dir string) error {
	vm, _ := d.Lab.HostOf(l.Caller)
	caller, _ := d.Topology.UA(l.Caller)
	args, err := g0a.CallerArgs(d.Topology, l.Call)
	if err != nil {
		return err
	}
	pcap, _, _, _ := captureFiles(dir, lab.MediaBridge)
	for i := 1; ; i++ {
		if err := d.Sleep(ctx, g0a.ReusePace(l.Call)); err != nil {
			return err
		}
		if done, err := l.Done(pcap); err != nil || done || i == l.Max {
			return err
		}
		name := UASpec(d.Topology, caller, "", nil).Name
		if err := g0a.PlaceCall(ctx, RemoteRuntime(d.Exec, d.SSH, vm.Mgmt), name, args[len(args)-1]); err != nil {
			return fmt.Errorf("later call %d: %w", i+1, err)
		}
	}
}

// endPair quits uas and removes their containers.
func endPair(ctx context.Context, d Deps, uas []uaRun) error {
	var errs []error
	for _, ua := range uas {
		vm, _ := d.Lab.HostOf(ua.name)
		rt := RemoteRuntime(d.Exec, d.SSH, vm.Mgmt)
		code, err := StopUA(ctx, rt, ua.spec.Name)
		if err == nil && code != 0 {
			err = fmt.Errorf("%s exited with %d", ua.name, code)
		}
		errs = append(errs, err, rt.Remove(ctx, ua.spec.Name))
	}
	return errors.Join(errs...)
}
