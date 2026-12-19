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

package hostcheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

const (
	kubeletPort = 10250
	tcpListen   = 10
)

type probes struct {
	dump      func(context.Context, sockdiag.Proto) (sockdiag.Dump, error)
	boundTCP  func() (inode uint64, closeFn func(), err error)
	procRoot  string
	nsAccess  func() error
	peerPidfd func() error
	netnsMode func() proc.NetNSMode
	vmgenid   func() (vm, bound bool, err error)
}

var host = probes{
	dump:      sockdiag.Read,
	boundTCP:  boundTCP,
	procRoot:  "/proc",
	nsAccess:  namespaceAccess,
	peerPidfd: proc.ProbePeerPidfd,
	netnsMode: proc.ProbeNetNSMode,
	vmgenid:   VMGenID,
}

// SelfCheck runs the checks the node must pass before it registers: the
// kubelet's listener and process are visible, the node holds each of
// Capabilities, it can read another user's namespaces, a sock_diag dump
// of the host completes and shows a TCP socket that is only bound, and
// SO_PEERPIDFD works. It records how network namespaces will be read and
// warns about a VM without vmgenid.
func SelfCheck(ctx context.Context) Report {
	return host.run(ctx)
}

func (p probes) run(ctx context.Context) Report {
	r := Report{NetNSMode: p.netnsMode()}
	add := func(name string, err error) {
		c := Check{Name: name, OK: err == nil}
		if err != nil {
			c.Detail = err.Error()
		}
		r.Checks = append(r.Checks, c)
	}
	ino, closeBound, boundErr := p.boundTCP()
	if boundErr == nil {
		defer closeBound()
	}
	tcp, err := p.dump(ctx, sockdiag.TCP)
	tcpErr := complete(tcp, err)
	add("kubelet-listener", kubeletListening(tcp, tcpErr))
	add("kubelet-process", kubeletRunning(p.procRoot))
	add("capabilities", capabilities(p.procRoot))
	add("namespace-access", p.nsAccess())
	udp, err := p.dump(ctx, sockdiag.UDP)
	add("sock-diag", errors.Join(tcpErr, complete(udp, err)))
	add("tcp-bound-only", boundSeen(tcp, errors.Join(boundErr, tcpErr), ino))
	add("peer-pidfd", p.peerPidfd())
	if vm, bound, err := p.vmgenid(); err != nil {
		r.Warnings = append(r.Warnings, "vmgenid: "+err.Error())
	} else if vm && !bound {
		r.Warnings = append(r.Warnings, "vmgenid: a VM without a bound vmgenid device")
	}
	return r
}

func complete(d sockdiag.Dump, err error) error {
	if err == nil && !d.Complete {
		err = errors.New("incomplete dump")
	}
	return err
}

// capabilities fails, naming them, unless the process has each of
// Capabilities in its effective set.
func capabilities(procRoot string) error {
	b, err := os.ReadFile(filepath.Join(procRoot, "self", "status"))
	if err != nil {
		return err
	}
	var eff uint64
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(l, "CapEff:"); ok {
			if eff, err = strconv.ParseUint(strings.TrimSpace(v), 16, 64); err != nil {
				return fmt.Errorf("CapEff: %w", err)
			}
		}
	}
	var missing []string
	for _, c := range Capabilities {
		if eff&(1<<c.Bit) == 0 {
			missing = append(missing, c.Name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	return nil
}

func kubeletListening(d sockdiag.Dump, err error) error {
	if err != nil {
		return fmt.Errorf("TCP dump: %w", err)
	}
	if slices.ContainsFunc(d.Sockets, func(s sockdiag.Socket) bool {
		return s.State == tcpListen && s.Local.Port() == kubeletPort
	}) {
		return nil
	}
	return fmt.Errorf("no TCP listener on port %d", kubeletPort)
}

func kubeletRunning(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if comm, err := os.ReadFile(filepath.Join(root, e.Name(), "comm")); err == nil && string(comm) == "kubelet\n" {
			return nil
		}
	}
	return fmt.Errorf("no kubelet process in %s", root)
}

// boundTCP binds a TCP socket to 127.0.0.1 without listening. Kernels
// before 6.8 leave such sockets out of a dump, and the socket scans would
// pass without seeing them.
func boundTCP() (uint64, func(), error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, nil, err
	}
	var st unix.Stat_t
	err = unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	if err == nil {
		err = unix.Fstat(fd, &st)
	}
	if err != nil {
		_ = unix.Close(fd)
		return 0, nil, err
	}
	return st.Ino, func() { _ = unix.Close(fd) }, nil
}

func boundSeen(d sockdiag.Dump, err error, ino uint64) error {
	if err != nil {
		return err
	}
	if slices.ContainsFunc(d.Sockets, func(s sockdiag.Socket) bool { return s.Inode == ino }) {
		return nil
	}
	return fmt.Errorf("the dump lacks a bound TCP socket, inode %d", ino)
}

var (
	// startStopped starts this binary as UID 65534, stopped by ptrace at
	// exec, so none of its code runs.
	startStopped = func() (*exec.Cmd, error) {
		cmd := exec.Command("/proc/self/exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: 65534, Gid: 65534},
			Ptrace:     true,
			Pdeathsig:  syscall.SIGKILL,
		}
		return cmd, cmd.Start()
	}
	statPath = func(path string) error {
		var st unix.Stat_t
		return unix.Stat(path, &st)
	}
)

// namespaceAccess reads the network namespace of a process of another
// user, which takes CAP_SYS_PTRACE over it, as the caller checks do.
func namespaceAccess() error {
	runtime.LockOSThread() // the tracer is the thread that started it
	defer runtime.UnlockOSThread()
	cmd, err := startStopped()
	if err != nil {
		return fmt.Errorf("start a process as UID 65534: %w", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	path := fmt.Sprintf("/proc/%d/ns/net", cmd.Process.Pid)
	if err := statPath(path); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return nil
}
