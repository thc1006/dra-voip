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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// relayWatch is pidwatch on the VM of relay, of namespace ns, watching
// its rtpengine for one run, in tools there. On the G2 path rtpengine is
// the child of parent, voip-relay.
type relayWatch struct {
	d      Deps
	dir    string // the run directory
	relay  string
	ns     string
	vm     lab.VM
	tools  string
	parent runjson.Target
	target runjson.Target
	done   chan struct{}
	out    []byte
	stderr []byte
	err    error
}

// watchRelay starts pidwatch, the one beside g0run, on the VM of relay,
// of namespace ns, for run rc: it watches the relay's rtpengine until it
// exits, or for timeout.
func watchRelay(ctx context.Context, d Deps, rc RunContext, relay, ns string, timeout time.Duration) (*relayWatch, error) {
	vm, n, err := relayProcess(ctx, d, relay, ns)
	var parent, target runjson.Target
	var argv []string
	if err == nil {
		target, argv, err = process(ctx, d, vm, n)
	}
	if err == nil && d.G2 {
		parent = target
		if n, err = rtpengineChild(ctx, d, vm, parent.PID); err == nil {
			target, argv, err = process(ctx, d, vm, n)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s's process: %w", relay, err)
	}
	pid := strconv.Itoa(target.PID)
	// Not the call's tool directory: ngquery may go to this VM too.
	w := &relayWatch{d: d, dir: rc.Dir, relay: relay, ns: ns, vm: vm, tools: path.Join(RunsDir, rc.RunID+"-pidwatch"),
		parent: parent, target: target, done: make(chan struct{})}
	if err := pushTool(ctx, d, rc.Dir, vm, "pidwatch", w.tools); err != nil {
		return nil, err
	}
	go func() {
		defer close(w.done)
		// pidwatch's output also goes to out.txt, which watching reads
		// while it runs.
		cmd := append([]string{"sudo", "-n", "--", "sh", "-c", `f=$1; shift; "$@" >"$f"; s=$?; cat -- "$f"; exit $s`, "sh",
			path.Join(w.tools, "out.txt"), path.Join(w.tools, "pidwatch"), "-pid", pid, "-timeout", timeout.String(),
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

// process reads pid's start time and command line on vm.
func process(ctx context.Context, d Deps, vm lab.VM, n int) (runjson.Target, []string, error) {
	pid := strconv.Itoa(n)
	stat, err := d.vm(ctx, vm.Name, "cat", "--", "/proc/"+pid+"/stat")
	var start uint64
	if err == nil {
		start, err = proc.StartTicks(stat)
	}
	cmdline, cerr := d.vm(ctx, vm.Name, "cat", "--", "/proc/"+pid+"/cmdline")
	if err = errors.Join(err, cerr); err != nil {
		return runjson.Target{}, nil, fmt.Errorf("process %s: %w", pid, err)
	}
	argv := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
	return runjson.Target{PID: n, StartTime: start, Cmdline: strings.Join(argv, " ")}, argv, nil
}

// rtpengineChildren returns the pids of the children of pid n on vm
// whose command is rtpengine.
func rtpengineChildren(ctx context.Context, d Deps, vm lab.VM, n int) ([]int, error) {
	// Go forks from whichever thread runs the goroutine: the child can be
	// under any thread's children.
	out, err := d.vm(ctx, vm.Name, "sh", "-c", fmt.Sprintf("cat /proc/%d/task/*/children", n))
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, f := range strings.Fields(string(out)) {
		comm, err := d.vm(ctx, vm.Name, "cat", "--", "/proc/"+f+"/comm")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(comm)) == "rtpengine" {
			c, err := strconv.Atoi(f)
			if err != nil {
				return nil, err
			}
			pids = append(pids, c)
		}
	}
	return pids, nil
}

// rtpengineChild returns the one rtpengine child of voip-relay's pid.
func rtpengineChild(ctx context.Context, d Deps, vm lab.VM, n int) (int, error) {
	pids, err := rtpengineChildren(ctx, d, vm, n)
	if err == nil && len(pids) != 1 {
		err = fmt.Errorf("%d rtpengine children of %d, want 1", len(pids), n)
	}
	if err != nil {
		return 0, err
	}
	return pids[0], nil
}

// termIfStarted, run by sh with a pid and its start time, sends the
// process SIGTERM only if field 22 of its stat, after the command name,
// is that start time.
const termIfStarted = `f=$(sed 's/.*) //' "/proc/$1/stat") || exit 1
set -- "$1" "$2" $f
[ "${22}" = "$2" ] || { echo "start time ${22}, not $2" >&2; exit 3; }
kill -TERM "$1"`

// stop deletes G0b's relay Pod without waiting, so kubelet stops
// rtpengine with SIGTERM; pidwatch times its exit. On the G2 path a Pod
// delete would drain the relay, which keeps its call, so stop sends the
// SIGTERM to rtpengine itself, in the one command that checks its start
// time.
func (w *relayWatch) stop(ctx context.Context) error {
	if !w.d.G2 {
		_, err := labOps{w.d}.kubectl(ctx, nil, "delete", "pod", w.relay, "-n", w.ns, "--wait=false")
		return err
	}
	err := w.watching(ctx)
	if err == nil {
		_, err = w.d.vm(ctx, w.vm.Name, "sudo", "-n", "--", "sh", "-c", termIfStarted, "sh",
			strconv.Itoa(w.target.PID), strconv.FormatUint(w.target.StartTime, 10))
	}
	if err != nil {
		return fmt.Errorf("rtpengine of %s: %w", w.relay, err)
	}
	return nil
}

// watching waits up to 10 s for pidwatch to print that it watches the
// target: a stop before that could end the process before pidwatch saw
// it run.
func (w *relayWatch) watching(ctx context.Context) error {
	want := fmt.Sprintf("watching %d", w.target.PID)
	end := w.d.Now().Add(10 * time.Second)
	for {
		out, err := w.d.vm(ctx, w.vm.Name, "cat", "--", path.Join(w.tools, "out.txt"))
		if err == nil && slices.Contains(strings.Split(string(out), "\n"), want) {
			return nil
		}
		select {
		case <-w.done:
			return fmt.Errorf("pidwatch ended before it watched %d: %v", w.target.PID, w.err)
		default:
		}
		if !w.d.Now().Before(end) {
			return fmt.Errorf("pidwatch did not watch %d within 10 s", w.target.PID)
		}
		if err := w.d.Sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

// restarted reports whether voip-relay, still the same process, has an
// rtpengine child again after the stop: then the stop did not end the
// relay and the run is void. Only a gone /proc entry or another start
// time means voip-relay ended; any other failed read is returned.
func (w *relayWatch) restarted(ctx context.Context) (bool, error) {
	pid := w.parent.PID
	stat, err := w.d.vm(ctx, w.vm.Name, "sh", "-c", fmt.Sprintf("[ -e /proc/%d ] || exit 0; cat /proc/%d/stat", pid, pid))
	if err != nil {
		return false, err
	}
	if len(stat) == 0 {
		return false, nil
	}
	start, err := proc.StartTicks(stat)
	if err != nil || start != w.parent.StartTime {
		return false, err
	}
	pids, err := rtpengineChildren(ctx, w.d, w.vm, pid)
	return len(pids) > 0, err
}

// watchPick is watchRelay of the relay Kamailio chose for call c of run
// rc on the G2 path, as the bridge capture shows it, in the namespace of
// its Pod.
func watchPick(ctx context.Context, d Deps, rc RunContext, c g0a.Call, timeout time.Duration) (*relayWatch, error) {
	t, err := chosenTopology(rc.Dir, d.Topology, c)
	var relay topology.Relay
	if err == nil {
		relay, err = t.Relay(t.Sets[c.Caller])
	}
	var out []byte
	if err == nil {
		out, err = labOps{d}.kubectl(ctx, nil, "get", "pods", "-A", "--field-selector", "metadata.name="+relay.Name,
			"-o", "jsonpath={.items[*].metadata.namespace}")
	}
	ns := strings.Fields(string(out))
	if err == nil && len(ns) != 1 {
		err = fmt.Errorf("%d Pods of relay %s, want 1", len(ns), relay.Name)
	}
	if err != nil {
		return nil, fmt.Errorf("the relay Kamailio chose: %w", err)
	}
	return watchRelay(ctx, d, rc, relay.Name, ns[0], timeout)
}

// end waits for pidwatch, which ends once the watched process exited or
// at its timeout, keeps what it printed and its polls as the stop's readings,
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
	if w.d.G2 {
		again, rerr := w.restarted(ctx)
		if rerr == nil {
			rerr = os.WriteFile(filepath.Join(w.dir, "injections", g0a.StopID+"-restarted.txt"), fmt.Appendf(nil, "%t\n", again), 0o644)
		}
		if rerr == nil && again {
			rerr = fmt.Errorf("voip-relay %d restarted rtpengine during the call: the run is void", w.parent.PID)
		}
		err = errors.Join(err, rerr)
	}
	_, rerr := w.d.vm(ctx, w.vm.Name, "rm", "-rf", "--", w.tools)
	return in, errors.Join(err, rerr)
}

// relayProcess returns the VM of relay's Pod and the pid there of its
// container's main process: rtpengine in G0b, voip-relay on the G2 path.
func relayProcess(ctx context.Context, d Deps, relay, ns string) (lab.VM, int, error) {
	vm, err := d.Lab.HostOf(relay)
	if err != nil {
		return lab.VM{}, 0, err
	}
	pod, err := labOps{d}.kubectl(ctx, nil, "get", "pod", relay, "-n", ns, "-o", "json")
	var cs []RunningImage
	if err == nil {
		cs, err = PodContainers(pod)
	}
	// The relay runs in the Pod's last container: the chart's relay Pod
	// has voip-relay's install as an init container before it.
	if err == nil && len(cs) == 0 {
		err = fmt.Errorf("pod %s has no container", relay)
	}
	var inspect []byte
	if err == nil {
		inspect, err = d.vm(ctx, vm.Name, "sudo", "-n", "crictl", "inspect", "-o", "json", cs[len(cs)-1].ContainerID)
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
