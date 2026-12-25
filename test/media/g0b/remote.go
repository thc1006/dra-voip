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
	"net/netip"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RunsDir holds a directory for each run on the ua VMs.
const RunsDir = "/var/lib/dravoip/runs"

// ErrSudo is sudo on a VM refusing or failing to find podman, so podman
// never ran.
var ErrSudo = errors.New("sudo on the lab VM cannot run podman")

// sudoFailed is the last stderr line of a remote command whose sudo probe
// failed; podman never prints it.
const sudoFailed = "dravoip: sudo -n -l podman failed"

// RemoteRuntime runs podman as root on host over ssh. Rootful: an ssh
// session has no XDG_RUNTIME_DIR, which rootless podman needs. sudo's own
// failure exits 1, as podman container exists does for a missing
// container, so each command first asks sudo -n -l podman, in the same
// session, whether podman may run and is found; when not, the call is
// ErrSudo. ssh's own failure, exit status 255, is lab.ErrTransport.
func RemoteRuntime(e lab.Exec, s lab.SSH, host netip.Addr) *containers.Runtime {
	script := `sudo -n -l podman >/dev/null || { echo "` + sudoFailed + `" >&2; exit 1; }; exec sudo -n podman "$@"`
	return &containers.Runtime{Name: "podman", Cmd: func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		argv, err := s.Argv(host, slices.Concat([]string{"sh", "-c", script, "sh"}, args))
		if err != nil {
			return nil, nil, err
		}
		stdout, stderr, err := e(ctx, argv, nil)
		if exit, ok := errors.AsType[*lab.ExitError](err); ok {
			lines := strings.Split(strings.TrimSpace(exit.Stderr), "\n")
			switch {
			case exit.Code == 255:
				err = fmt.Errorf("ssh to %v: %w: %s", host, lab.ErrTransport, exit.Stderr)
			case exit.Code == 1 && lines[len(lines)-1] == sudoFailed:
				err = fmt.Errorf("%v: %w: %s", host, ErrSudo, strings.TrimSpace(exit.Stderr))
			default:
				err = &containers.ExitError{Code: exit.Code, Stderr: exit.Stderr}
			}
		}
		return stdout, stderr, err
	}}
}

// UASpec is ua's container on its ua VM for run runID: the G0a UA on the
// VM's own addresses, with its in and out directories under RunsDir. The
// UA runs under SCHED_FIFO at MediaPriority, which needs SYS_NICE.
func UASpec(t topology.Topology, ua topology.UA, runID string, args []string) containers.Spec {
	dir := path.Join(RunsDir, runID, ua.Name)
	return containers.Spec{Name: t.Network + "-" + ua.Name, Image: g0a.PjsuaImage, HostNetwork: true,
		Labels: map[string]string{"io.dravoip.tool": "g0run", "io.dravoip.run": runID},
		Tmpfs:  []string{"/run/pjsua:rw,size=256m,mode=1777"},
		Mounts: []containers.Mount{
			{Host: path.Join(dir, "out"), Container: "/out"},
			{Host: path.Join(dir, "in"), Container: "/in", ReadOnly: true},
		},
		CapAdd:  []string{"SYS_NICE"},
		Args:    append([]string{"chrt", "-f", strconv.Itoa(MediaPriority), "pjsua-wrapper", "/out"}, args...),
		Secrets: g0a.Secrets(ua)}
}

// MediaPriority is the SCHED_FIFO priority of G0b's media processes, pjsua
// and rtpengine: on the lab's VMs a woken media thread under the default
// policy can wait a few milliseconds for a CPU, longer than the callee's
// jitter buffer allows.
const MediaPriority = 20

// PushRunDir puts the inputs of run runID, laid out under dir by
// g0a.Prepare, where the run reads them: Kamailio's config on cp, in the
// directory its static Pod mounts, and each UA's as PushUAInputs does.
// Each file is copied on its own and checked against the local manifest
// (lab.PushFiles). The run's directories must not exist yet. It returns
// the files pushed to each VM, keyed by VM name, relative to the run's
// directory there.
func PushRunDir(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, dir, runID string, calls ...g0a.Call) (map[string]lab.Manifest, error) {
	if err := checkRunID(runID); err != nil {
		return nil, err
	}
	cp, err := l.HostOf("kamailio")
	if err != nil {
		return nil, err
	}
	kdir := path.Join(KamailioDir, runID)
	m, err := lab.PushFiles(ctx, e, s, cp.Mgmt, filepath.Join(dir, "kamailio"), kdir)
	if err != nil {
		return nil, fmt.Errorf("pushing run %s: %w", runID, err)
	}
	if err := readable(ctx, e, s, cp.Mgmt, kdir); err != nil {
		return nil, fmt.Errorf("pushing run %s, made %s:%s: %w", runID, cp.Name, kdir, err)
	}
	pushed, err := PushUAInputs(ctx, e, s, l, dir, runID, calls...)
	if err != nil {
		return nil, fmt.Errorf("%w; made %s:%s too", err, cp.Name, kdir)
	}
	pushed[cp.Name] = m
	return pushed, nil
}

// readable makes dir on host readable by all: g0run's umask 077 makes the
// files 0600 and scp keeps the mode, while Kamailio and pjsua read them as
// other users.
func readable(ctx context.Context, e lab.Exec, s lab.SSH, host netip.Addr, dir string) error {
	_, _, err := onVM(ctx, e, s, host, nil, "chmod", "-R", "u=rwX,go=rX", "--", dir)
	return err
}

// PushUAInputs puts each UA's in files of run runID, laid out under dir by
// g0a.LayOutUAs, on its ua VM, beside an out directory every user can
// write. It returns the files pushed as PushRunDir does.
func PushUAInputs(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, dir, runID string, calls ...g0a.Call) (map[string]lab.Manifest, error) {
	return pushUAs(ctx, e, s, l, dir, runID, uaNames(calls))
}

// pushUAs is PushUAInputs for the UAs uas.
func pushUAs(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, dir, runID string, uas []string) (map[string]lab.Manifest, error) {
	if err := checkRunID(runID); err != nil {
		return nil, err
	}
	var made []string
	fail := func(err error) (map[string]lab.Manifest, error) {
		return nil, fmt.Errorf("pushing run %s, made %q: %w", runID, made, err)
	}
	pushed := map[string]lab.Manifest{}
	run := path.Join(RunsDir, runID)
	for _, ua := range uas {
		vm, err := l.HostOf(ua)
		if err != nil {
			return fail(err)
		}
		uaDir := path.Join(run, ua)
		// The first UA on a VM makes the run's directory there.
		mk := `mkdir -- "$2" && install -d -m 0777 -- "$3"`
		if _, ok := pushed[vm.Name]; !ok {
			mk = `mkdir -- "$1" && ` + mk
		}
		if _, _, err := onVM(ctx, e, s, vm.Mgmt, nil, "sh", "-c", mk, "sh", run, uaDir, uaDir+"/out"); err != nil {
			return fail(err)
		}
		made = append(made, vm.Name+":"+uaDir)
		m, err := lab.PushFiles(ctx, e, s, vm.Mgmt, filepath.Join(dir, ua, "in"), uaDir+"/in")
		if err != nil {
			return fail(err)
		}
		if err := readable(ctx, e, s, vm.Mgmt, uaDir+"/in"); err != nil {
			return fail(err)
		}
		// pjsua reads its input as uid 10001, which has no user on the
		// VM, so sudo -u would refuse it.
		id := strconv.Itoa(runUser)
		if _, _, err := onVM(ctx, e, s, vm.Mgmt, nil, "sudo", "-n", "--", "setpriv", "--reuid="+id, "--regid="+id, "--clear-groups",
			"--", "head", "-c", "1", "--", uaDir+"/in/tone.wav"); err != nil {
			return fail(fmt.Errorf("uid %d cannot read the play file: %w", runUser, err))
		}
		for _, f := range m {
			f.Rel = ua + "/in/" + f.Rel
			pushed[vm.Name] = append(pushed[vm.Name], f)
		}
	}
	return pushed, nil
}

// PullOutputs collects each UA's out files of run runID into its out
// directory under dir, where g0a.Analyze reads them. That directory must be
// the empty one g0a.Prepare made: a retry after a part pull fails rather
// than mix two pulls, so the caller empties it first. Each file is copied
// on its own and checked against the remote manifest (lab.PullFiles). It
// returns the files pulled from each VM, keyed by VM name, relative to the
// run's directory there.
func PullOutputs(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, dir, runID string, calls ...g0a.Call) (map[string]lab.Manifest, error) {
	return pullUAs(ctx, e, s, l, dir, runID, uaNames(calls))
}

// pullUAs is PullOutputs for the UAs uas.
func pullUAs(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, dir, runID string, uas []string) (map[string]lab.Manifest, error) {
	if err := checkRunID(runID); err != nil {
		return nil, err
	}
	pulled := map[string]lab.Manifest{}
	for _, ua := range uas {
		vm, err := l.HostOf(ua)
		if err != nil {
			return nil, err
		}
		m, err := lab.PullFiles(ctx, e, s, vm.Mgmt, path.Join(RunsDir, runID, ua, "out"), filepath.Join(dir, ua, "out"))
		if err != nil {
			return nil, fmt.Errorf("collecting the outputs of %s, run %s: %w", ua, runID, err)
		}
		for _, f := range m {
			f.Rel = ua + "/out/" + f.Rel
			pulled[vm.Name] = append(pulled[vm.Name], f)
		}
	}
	return pulled, nil
}

// UAState is what a run knows of a UA container on its ua VM: running,
// exited, absent, or unknown when the VM did not answer or podman gave
// another status. A lost ssh connection says nothing of the container,
// which may still run.
type UAState string

const (
	UARunning UAState = "running"
	UAExited  UAState = "exited"
	UAAbsent  UAState = "absent"
	UAUnknown UAState = "unknown"
)

// QueryUA returns the state of UA container name of run runID; a container
// of that name from another run is an error.
func QueryUA(ctx context.Context, rt *containers.Runtime, name, runID string) (UAState, error) {
	switch ok, err := rt.Exists(ctx, name); {
	case err != nil:
		return UAUnknown, err
	case !ok:
		return UAAbsent, nil
	}
	run, err := rt.Label(ctx, name, "io.dravoip.run")
	if err == nil && run != runID {
		err = fmt.Errorf("%s is of run %q, not %s", name, run, runID)
	}
	if err != nil {
		return UAUnknown, err
	}
	out, _, err := rt.Cmd(ctx, "container", "inspect", "--format", "{{.State.Status}}", name)
	if err != nil {
		return UAUnknown, err
	}
	switch st := UAState(strings.TrimSpace(string(out))); st {
	case UARunning, UAExited:
		return st, nil
	default:
		return UAUnknown, fmt.Errorf("%s has podman status %q, neither running nor exited", name, st)
	}
}

// StopUA stops UA container name and returns its exit code: q first, so
// pjsua writes its WAV lengths, then podman stop when q did not end it. It
// counts as stopped only once podman wait has returned; a UA that needed
// podman stop is an error.
func StopUA(ctx context.Context, rt *containers.Runtime, name string) (int, error) {
	code, err := g0a.QuitUA(ctx, rt, name)
	if err == nil {
		return code, nil
	}
	if serr := rt.Stop(ctx, name, 10*time.Second); serr != nil {
		return 0, errors.Join(err, serr)
	}
	code, werr := rt.Wait(ctx, name)
	if werr != nil {
		return 0, errors.Join(err, werr)
	}
	return code, fmt.Errorf("%s did not quit on q and was stopped: %w", name, err)
}
