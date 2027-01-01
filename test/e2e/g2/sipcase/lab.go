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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	e2ekind "github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labMain is the lab subcommand of the package comment.
func labMain(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("lab", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sshDir := fs.String("ssh", "", "")
	sipua := fs.String("sipua", "", "")
	out := fs.String("out", "", "")
	a := fs.String("a", "", "")
	b := fs.String("b", "", "")
	calls := fs.String("calls", "", "")
	limit := fs.Duration("limit", 3*time.Minute, "")
	caller := fs.String("a-ua", "ua-a", "")
	callee := fs.String("b-ua", "ua-b", "")
	rtp := fs.Uint("rtp", 0, "")
	kamailio := fs.String("kamailio", "", "")
	registrar := fs.String("registrar", "", "")
	realm := fs.String("realm", "", "")
	password := fs.String("password", "", "")
	number := fs.String("number", "", "")
	runID := fs.String("run", lab.NewRunID(), "")
	var beside []string
	fs.Func("beside", "", func(id string) error {
		beside = append(beside, id)
		return nil
	})
	if fs.Parse(args) != nil || fs.NArg() > 0 || *sshDir == "" || *sipua == "" || *out == "" || *limit <= 0 ||
		*caller == *callee || *rtp > 65534 || *calls != "" && *a+*b+*registrar != "" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	var login labLogin
	if *registrar+*realm+*password+*number != "" {
		ip, err := netip.ParseAddr(*registrar)
		if err != nil || *realm == "" || *password == "" || *number == "" {
			_, _ = fmt.Fprintln(stderr, usage)
			return 2
		}
		login = labLogin{ip, *realm, *password, *number}
	}
	var proxy netip.Addr
	if *kamailio != "" {
		var err error
		if proxy, err = netip.ParseAddr(*kamailio); err != nil || login.registrar.IsValid() {
			_, _ = fmt.Fprintln(stderr, usage)
			return 2
		}
	}
	dir, err := filepath.Abs(*out)
	if err == nil {
		s := lab.SSH{User: "dravoip", Key: filepath.Join(*sshDir, "id_ed25519"), KnownHosts: filepath.Join(*sshDir, "known_hosts")}
		err = labCall(ctx, lab.LocalExec(), s, dir, *sipua, labOptions{caller: *caller, callee: *callee,
			scripts: map[string]string{*caller: *a, *callee: *b}, calls: *calls, rtp: uint16(*rtp), runID: *runID, beside: beside, limit: *limit, login: login, kamailio: proxy}, stderr)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sipcase: %v\n", err)
		return 1
	}
	return 0
}

// labOptions are the call that lab's flags ask for: each UA's script,
// empty for none, or the file of the caller's scripts of many calls, the
// RTP port of both UAs, 0 for their own, the runs whose containers may be on
// their VMs, and Kamailio's address, if not G0b's.
type labOptions struct {
	caller, callee string
	scripts        map[string]string
	calls          string
	rtp            uint16
	runID          string
	beside         []string
	limit          time.Duration
	login          labLogin
	kamailio       netip.Addr
}

// A labLogin, if set, has both UAs register at registrar as their names,
// with one password, and call through it. The caller calls number.
type labLogin struct {
	registrar               netip.Addr
	realm, password, number string
}

// topology is G0b's, or for a call of ua-e to ua-j g2.LabTopology, with the
// RTP port and the login of o, without relays, as Kamailio or the registrar
// picks the relay. called is the URI to call.
func (o labOptions) topology() (t topology.Topology, called string, err error) {
	t = topology.G0b()
	if _, err := t.UA(o.caller); err != nil {
		t = g2.LabTopology()
	}
	t.Relays, t.Sets = nil, nil
	if o.kamailio.IsValid() {
		t.Kamailio.IP = o.kamailio
	}
	for i, ua := range t.UAs {
		if o.rtp != 0 && (ua.Name == o.caller || ua.Name == o.callee) {
			t.UAs[i].RTPPort = o.rtp
		}
		if o.login.registrar.IsValid() {
			t.UAs[i].Auth = &topology.Auth{User: ua.Name, Password: o.login.password}
		}
	}
	to, err := t.UA(o.callee)
	if err != nil {
		return t, "", err
	}
	if !o.login.registrar.IsValid() {
		return t, uri(to), nil
	}
	t.Registrar, t.Realm = o.login.registrar, o.login.realm
	return t, "sip:" + o.login.number + "@" + t.Realm, nil
}

// labCall places the call of o on the lab, and leaves in dir what kind
// leaves there, the UAs' play files, the run ID, the topology and
// the mirror's files. When the call passes, it writes the mirror's
// error, if any, to stderr.
func labCall(ctx context.Context, e lab.Exec, s lab.SSH, dir, sipua string, o labOptions, stderr io.Writer) error {
	l, runID := lab.G0b(), o.runID
	t, called, err := o.topology()
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(sipua)
	if err != nil {
		return err
	}
	steps := map[string][]byte{}
	for ua, p := range o.scripts {
		if p == "" {
			continue
		}
		if steps[ua], err = readScript(p, called); err != nil {
			return err
		}
	}
	if o.calls != "" {
		if steps[o.caller], err = readCalls(o.calls, called); err != nil {
			return err
		}
		steps[o.callee] = []byte("{}")
	}
	top, err := json.Marshal(t)
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	if err == nil {
		// Not MkdirAll: an earlier call's triggers would go out at once.
		err = os.Mkdir(filepath.Join(dir, "triggers"), 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "topology.json"), top, 0o644)
	}
	if err != nil {
		return err
	}
	// The scripts end the call. The duration is the least that g0a allows,
	// for a play file that sipua does not read.
	calls := []g0a.Call{{Caller: o.caller, Callee: o.callee, Duration: 5 * time.Second}}
	if err := labPush(ctx, e, s, l, t, dir, runID, calls, bin, steps); err != nil {
		return err
	}
	m := &labMirror{e: e, s: s, l: l, uas: []string{o.caller, o.callee}, dir: dir, runID: runID}
	mctx, cancel := context.WithCancel(ctx)
	var merr error
	var wg sync.WaitGroup
	wg.Go(func() { merr = m.run(mctx) })
	err = labRun(ctx, e, s, l, t, dir, runID, calls, slices.Collect(maps.Keys(steps)), o.calls != "", o.beside, o.limit)
	cancel()
	wg.Wait()
	if o.calls != "" {
		err = errors.Join(err, splitCalls(dir, o.caller, o.callee))
	}
	if err != nil {
		// A trigger that did not reach a UA may be why the call failed.
		return errors.Join(err, merr)
	}
	if merr != nil {
		_, _ = fmt.Fprintf(stderr, "sipcase: the call passed, but: %v\n", merr)
	}
	return nil
}

// readCalls reads the scripts of many calls at path, a JSON object by the
// calls' names, as readScript does one.
func readCalls(path, to string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	calls := map[string][]map[string]any{}
	if err := json.Unmarshal(b, &calls); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, steps := range calls {
		sendTo(steps, to)
	}
	return json.Marshal(calls)
}

// splitCalls moves what uas wrote of each call in dir/UA/out to
// dir/calls/CALL/UA/out, so that dir/calls/CALL has the UAs' files where a run
// of one call has them.
func splitCalls(dir string, uas ...string) error {
	for _, ua := range uas {
		out := filepath.Join(dir, ua, "out")
		entries, err := os.ReadDir(out)
		if err != nil {
			return err
		}
		for _, d := range entries {
			if !d.IsDir() {
				continue
			}
			to := filepath.Join(dir, "calls", d.Name(), ua)
			if err := os.MkdirAll(to, 0o755); err != nil {
				return err
			}
			if err := os.Rename(filepath.Join(out, d.Name()), filepath.Join(to, "out")); err != nil {
				return err
			}
		}
	}
	return nil
}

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
// triggers directory as /triggers, read only. The script is one of many
// calls if many.
func labSpec(t topology.Topology, ua topology.UA, runID string, script, many bool) containers.Spec {
	s := g0b.UASpec(t, ua, runID, nil)
	s.Args = append([]string{"chrt", "-f", strconv.Itoa(g0b.MediaPriority)}, sipuaArgs(t, ua, script && !many)...)
	// With more Ps, Go's background sweeper can spin on the CPU of the thread
	// it waits for, which SCHED_FIFO then never runs.
	s.Env = map[string]string{"GOMAXPROCS": "1"}
	if many {
		s.Args = append(s.Args, "-calls", "/in/script.json")
	}
	s.Mounts = append(s.Mounts, containers.Mount{Host: labTriggers(runID), Container: "/triggers", ReadOnly: true})
	return s
}

// labRun runs the UAs of calls, pushed by labPush for run runID, on their
// VMs of l: each callee, then each caller once its callee is up, as
// labBound says. The UAs in scripted get their script, one of many calls if
// many: a callee then answers calls until labRun stops it, once each caller
// has exited. It stops a UA that
// has not exited within limit of the wait for it, after noteStop, pulls every
// UA's outputs into dir, also after a UA failed, and removes the containers.
// It starts nothing on a VM that has a container of a G0b run or of a lab
// run not in beside, running or not; the caller holds the lab lock, so no
// other lab run starts one meanwhile.
func labRun(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, t topology.Topology, dir, runID string, calls []g0a.Call, scripted []string, many bool, beside []string, limit time.Duration) (err error) {
	var callees, callers []string
	for _, c := range calls {
		callees, callers = append(callees, c.Callee), append(callers, c.Caller)
	}
	vms, err := labVMs(l, slices.Concat(callees, callers))
	if err != nil {
		return err
	}
	for _, vm := range vms {
		rt := g0b.RemoteRuntime(e, s, vm.Mgmt)
		found, _, err := rt.Owned(ctx, "io.dravoip.tool=g0run")
		var left []string
		for _, name := range found {
			run := ""
			if err == nil && len(beside) > 0 {
				run, err = rt.Label(ctx, name, "io.dravoip.run")
			}
			if run == "" || !slices.Contains(beside, run) {
				left = append(left, name)
			}
		}
		if err == nil && len(left) > 0 {
			err = fmt.Errorf("it has the containers %q", left)
		}
		if err != nil {
			return fmt.Errorf("run %s cannot start on %s: %w", runID, vm.Name, err)
		}
	}
	type labUA struct {
		name string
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
		return end(u, func(ctx context.Context, name string) error {
			return errors.Join(noteStop(dir, u.name), u.rt.Stop(ctx, name, stopWait))
		})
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
		u := labUA{name, g0b.RemoteRuntime(e, s, vm.Mgmt), labSpec(t, ua, runID, slices.Contains(scripted, name), many)}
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
		if many && slices.Contains(callees, u.name) {
			errs = append(errs, end(u, func(ctx context.Context, name string) error { return u.rt.Stop(ctx, name, stopWait) }))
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

// labBound waits up to limit for ua of run runID to be ready for a call, or
// to exit before that. It is ready once it has bound its SIP socket, which
// sipua shows by creating sip.log, or, when t has a registrar, once it has
// registered there.
func labBound(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, t topology.Topology, runID, ua string, limit time.Duration) error {
	vm, err := l.HostOf(ua)
	if err != nil {
		return err
	}
	file, up := "sip.log", "bound its SIP socket"
	if t.Registrar.IsValid() {
		file, up = sipua.Registered, "registered"
	}
	log := path.Join(g0b.RunsDir, runID, ua, "out", file)
	rt := g0b.RemoteRuntime(e, s, vm.Mgmt)
	var serr error
	var exited bool
	_, ok := e2ekind.WaitFor(limit, func() bool {
		// The state first: a UA that has exited writes no file after. A
		// state that cannot be read is read again.
		state, _ := g0b.QueryUA(ctx, rt, t.Network+"-"+ua, runID)
		_, serr = fs.Stat(s.FS(ctx, e, vm.Mgmt), log[1:])
		unbound := errors.Is(serr, fs.ErrNotExist)
		exited = unbound && state == g0b.UAExited
		return exited || !unbound
	})
	switch {
	case exited:
		return fmt.Errorf("%s exited before it %s: no %s on %s", ua, up, log, vm.Name)
	case !ok:
		return fmt.Errorf("%s had not %s within %v: no %s on %s", ua, up, limit, log, vm.Name)
	case serr != nil:
		return fmt.Errorf("waiting for %s's %s: %w", ua, file, serr)
	}
	return nil
}

// pushUAs is labPush's push; tests replace it.
var pushUAs = g0b.PushUAInputs

// pullOutputs is labRun's pull; tests replace it.
var pullOutputs = g0b.PullOutputs
