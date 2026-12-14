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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// relayWatch is pidwatch on relay-1's VM, watching relay-1's rtpengine
// for one run, in tools there.
type relayWatch struct {
	d      Deps
	dir    string // the run directory
	vm     lab.VM
	tools  string
	target runjson.Target
	done   chan struct{}
	out    []byte
	stderr []byte
	err    error
}

// watchRelay starts pidwatch, the one beside g0run, on relay-1's VM for
// run rc: it watches relay-1's rtpengine until it exits, or for timeout.
func watchRelay(ctx context.Context, d Deps, rc RunContext, timeout time.Duration) (*relayWatch, error) {
	relay := d.Topology.Relays[0].Name
	vm, n, err := relayProcess(ctx, d, relay)
	if err != nil {
		return nil, err
	}
	pid := strconv.Itoa(n)
	stat, err := d.vm(ctx, vm.Name, "cat", "--", "/proc/"+pid+"/stat")
	var start uint64
	if err == nil {
		start, err = proc.StartTicks(stat)
	}
	cmdline, cerr := d.vm(ctx, vm.Name, "cat", "--", "/proc/"+pid+"/cmdline")
	if err = errors.Join(err, cerr); err != nil {
		return nil, fmt.Errorf("%s's process %s: %w", relay, pid, err)
	}
	argv := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
	// Not the call's tool directory: ngquery may go to this VM too.
	w := &relayWatch{d: d, dir: rc.Dir, vm: vm, tools: path.Join(RunsDir, rc.RunID+"-pidwatch"),
		target: runjson.Target{PID: n, StartTime: start, Cmdline: strings.Join(argv, " ")}, done: make(chan struct{})}
	if err := pushTool(ctx, d, rc.Dir, vm, "pidwatch", w.tools); err != nil {
		return nil, err
	}
	go func() {
		defer close(w.done)
		cmd := append([]string{"sudo", "-n", "--", path.Join(w.tools, "pidwatch"), "-pid", pid, "-timeout", timeout.String(),
			"-polls", path.Join(w.tools, "polls.txt"), "--"}, argv...)
		w.out, w.stderr, w.err = onVM(ctx, d.Exec, d.SSH, vm.Mgmt, nil, cmd...)
	}()
	return w, nil
}

// pushTool copies lab tool name, beside g0run, to remote on vm, through
// a copy under the run directory dir that it removes after; tests replace
// it.
var pushTool = func(ctx context.Context, d Deps, dir string, vm lab.VM, name, remote string) error {
	bin, err := lab.Tool(name)
	if err != nil {
		return err
	}
	local := filepath.Join(dir, "tools-"+vm.Name)
	defer func() { _ = os.RemoveAll(local) }()
	src, err := os.Open(bin)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	if err := os.MkdirAll(local, 0o700); err != nil {
		return err
	}
	dst, err := os.OpenFile(filepath.Join(local, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if err = errors.Join(err, dst.Close()); err != nil {
		return err
	}
	_, err = lab.PushFiles(ctx, d.Exec, d.SSH, vm.Mgmt, local, remote)
	return err
}

// stop deletes relay-1's Pod without waiting, so kubelet stops rtpengine
// with SIGTERM; pidwatch times its exit.
func (w *relayWatch) stop(ctx context.Context) error {
	_, err := labOps{w.d}.kubectl(ctx, nil, "delete", "pod", w.d.Topology.Relays[0].Name, "-n", lab.Namespace, "--wait=false")
	return err
}

// end waits for pidwatch, which ends once relay-1 exited or at its
// timeout, keeps what it printed and its polls as the stop's readings,
// removes it from the VM and returns the stop, on the VM's clock.
func (w *relayWatch) end(ctx context.Context) (runjson.Injection, error) {
	select {
	case <-w.done:
	case <-ctx.Done():
		return runjson.Injection{}, fmt.Errorf("pidwatch on %s: %w", w.vm.Name, ctx.Err())
	}
	in := g0a.PidwatchStop(string(w.out), string(w.stderr), w.err, w.vm.Name, w.target)
	err := os.MkdirAll(filepath.Join(w.dir, "injections"), 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(w.dir, "injections", g0a.StopID+".readings.txt"), w.out, 0o644)
	}
	// pidwatch writes its polls only when it ends well.
	if w.err == nil {
		polls, perr := w.d.vm(ctx, w.vm.Name, "cat", "--", path.Join(w.tools, "polls.txt"))
		if perr == nil {
			perr = os.WriteFile(filepath.Join(w.dir, "injections", g0a.StopID+"-polls.readings.txt"), polls, 0o644)
		}
		err = errors.Join(err, perr)
	}
	_, rerr := w.d.vm(ctx, w.vm.Name, "rm", "-rf", "--", w.tools)
	return in, errors.Join(err, rerr)
}

// relayProcess returns the VM of relay's Pod and the pid of its rtpengine
// there.
func relayProcess(ctx context.Context, d Deps, relay string) (lab.VM, int, error) {
	vm, err := d.Lab.HostOf(relay)
	if err != nil {
		return lab.VM{}, 0, err
	}
	pod, err := labOps{d}.kubectl(ctx, nil, "get", "pod", relay, "-n", lab.Namespace, "-o", "json")
	var cs []RunningImage
	if err == nil {
		cs, err = PodContainers(pod)
	}
	if err == nil && len(cs) != 1 {
		err = fmt.Errorf("pod %s has %d containers, want 1", relay, len(cs))
	}
	var inspect []byte
	if err == nil {
		inspect, err = d.vm(ctx, vm.Name, "sudo", "-n", "crictl", "inspect", "-o", "json", cs[0].ContainerID)
	}
	var info struct{ Info struct{ Pid int } }
	if err == nil {
		err = json.Unmarshal(inspect, &info)
	}
	if err != nil {
		return lab.VM{}, 0, fmt.Errorf("%s's process: %w", relay, err)
	}
	return vm, info.Info.Pid, nil
}
