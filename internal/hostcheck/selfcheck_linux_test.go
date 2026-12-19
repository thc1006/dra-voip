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
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

var checkNames = []string{"kubelet-listener", "kubelet-process", "capabilities", "namespace-access", "sock-diag", "tcp-bound-only", "peer-pidfd"}

// boundSocket stands for the socket the check binds without listening.
var boundSocket = sockdiag.Socket{Proto: sockdiag.TCP, Local: netip.MustParseAddrPort("127.0.0.1:41234"), State: 7, Inode: 4242}

// passing returns probes of a host where every check passes.
func passing(t *testing.T) *probes {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "1", "comm"), "systemd\n")
	writeFile(t, filepath.Join(root, "812", "comm"), "kubelet\n")
	writeFile(t, filepath.Join(root, "self", "status"), "Name:\tdra-voip-node\nCapEff:\t00000000000810ed\n")
	listener := sockdiag.Socket{Proto: sockdiag.TCP, Local: netip.MustParseAddrPort("[::]:10250"), State: 10, Inode: 7}
	return &probes{
		dump: func(_ context.Context, p sockdiag.Proto) (sockdiag.Dump, error) {
			d := sockdiag.Dump{Complete: true}
			if p == sockdiag.TCP {
				d.Sockets = []sockdiag.Socket{listener, boundSocket}
			}
			return d, nil
		},
		boundTCP:  func() (uint64, func(), error) { return boundSocket.Inode, func() {}, nil },
		procRoot:  root,
		nsAccess:  func() error { return nil },
		peerPidfd: func() error { return nil },
		netnsMode: func() proc.NetNSMode { return proc.NetNSProc },
		vmgenid:   func() (bool, bool, error) { return true, true, nil },
	}
}

func failed(r Report) []string {
	var names []string
	for _, c := range r.Checks {
		if !c.OK {
			if c.Detail == "" {
				names = append(names, c.Name+" without detail")
			}
			names = append(names, c.Name)
		}
	}
	return names
}

// The capabilities check names each capability the node lacks.
func TestSelfCheckCapabilities(t *testing.T) {
	for _, c := range []struct{ eff, want string }{
		{"00000000000810ed", ""},
		{"000001ffffffffff", ""},
		{"00000000000810ec", "missing CHOWN"},
		{"00000000000010c9", "missing DAC_READ_SEARCH, KILL, SYS_PTRACE"},
		{"0000000000000000", "missing CHOWN, DAC_READ_SEARCH, FOWNER, KILL, NET_ADMIN, SETGID, SETUID, SYS_PTRACE"},
		{"810ed;", `CapEff: strconv.ParseUint: parsing "810ed;": invalid syntax`},
		{"", "/self/status: no such file or directory"},
	} {
		p := passing(t)
		status := filepath.Join(p.procRoot, "self", "status")
		writeFile(t, status, "CapInh:\t0000000000000000\nCapEff:\t"+c.eff+"\n")
		if c.eff == "" {
			if err := os.Remove(status); err != nil {
				t.Fatal(err)
			}
		}
		var got string
		for _, ch := range p.run(t.Context()).Checks {
			if ch.Name == "capabilities" {
				got = ch.Detail
			}
		}
		if got != c.want && (c.want == "" || !strings.HasSuffix(got, c.want)) {
			t.Errorf("CapEff %q: detail %q, want %q", c.eff, got, c.want)
		}
	}
}

// Each capability's number is the kernel's.
func TestCapabilityNumbers(t *testing.T) {
	want := map[string]int{"CHOWN": unix.CAP_CHOWN, "DAC_READ_SEARCH": unix.CAP_DAC_READ_SEARCH, "FOWNER": unix.CAP_FOWNER, "KILL": unix.CAP_KILL,
		"NET_ADMIN": unix.CAP_NET_ADMIN, "SETGID": unix.CAP_SETGID, "SETUID": unix.CAP_SETUID, "SYS_PTRACE": unix.CAP_SYS_PTRACE}
	if len(Capabilities) != len(want) {
		t.Errorf("%d capabilities, want %d", len(Capabilities), len(want))
	}
	for _, c := range Capabilities {
		if n, ok := want[c.Name]; !ok || n != c.Bit {
			t.Errorf("%s is %d, want %d", c.Name, c.Bit, n)
		}
	}
}

func TestSelfCheckReport(t *testing.T) {
	r := passing(t).run(t.Context())
	var names []string
	for _, c := range r.Checks {
		names = append(names, c.Name)
	}
	if !r.OK() || !slices.Equal(names, checkNames) || r.NetNSMode != proc.NetNSProc || len(r.Warnings) != 0 {
		t.Fatalf("passing host: %+v", r)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*probes)
		want   []string
	}{
		{"no listener on 10250", func(p *probes) {
			p.dump = func(context.Context, sockdiag.Proto) (sockdiag.Dump, error) {
				return sockdiag.Dump{Complete: true, Sockets: []sockdiag.Socket{
					{Proto: sockdiag.TCP, Local: netip.MustParseAddrPort("[::]:10251"), State: 10, Inode: 7},
					{Proto: sockdiag.TCP, Local: netip.MustParseAddrPort("10.77.0.5:10250"), State: 1, Inode: 8},
					boundSocket,
				}}, nil
			}
		}, []string{"kubelet-listener"}},
		{"no kubelet process", func(p *probes) {
			p.procRoot = t.TempDir()
			writeFile(t, filepath.Join(p.procRoot, "self", "status"), "CapEff:\t00000000000810ed\n")
		}, []string{"kubelet-process"}},
		{"namespace of another user", func(p *probes) { p.nsAccess = func() error { return os.ErrPermission } }, []string{"namespace-access"}},
		{"incomplete dump", func(p *probes) {
			p.dump = func(context.Context, sockdiag.Proto) (sockdiag.Dump, error) {
				return sockdiag.Dump{}, errors.New("EPERM")
			}
		}, []string{"kubelet-listener", "sock-diag", "tcp-bound-only"}},
		{"UDP dump incomplete", func(p *probes) {
			tcp := p.dump
			p.dump = func(ctx context.Context, proto sockdiag.Proto) (sockdiag.Dump, error) {
				if proto == sockdiag.UDP {
					return sockdiag.Dump{}, nil
				}
				return tcp(ctx, proto)
			}
		}, []string{"sock-diag"}},
		{"bound TCP socket not in the dump", func(p *probes) { p.boundTCP = func() (uint64, func(), error) { return 4243, func() {}, nil } }, []string{"tcp-bound-only"}},
		{"cannot bind", func(p *probes) {
			p.boundTCP = func() (uint64, func(), error) { return boundSocket.Inode, nil, errors.New("EADDRNOTAVAIL") }
		}, []string{"tcp-bound-only"}},
		{"no SO_PEERPIDFD", func(p *probes) { p.peerPidfd = func() error { return errors.New("ENOPROTOOPT") } }, []string{"peer-pidfd"}},
	} {
		p := passing(t)
		tc.mutate(p)
		if r := p.run(t.Context()); r.OK() || !slices.Equal(failed(r), tc.want) {
			t.Errorf("%s: failed %q, want %q", tc.name, failed(r), tc.want)
		}
	}
	for _, tc := range []struct {
		vm, bound bool
		err       error
		warn      bool
	}{
		{true, false, nil, true},
		{false, false, nil, false},
		{true, true, nil, false},
		{false, false, os.ErrNotExist, true},
	} {
		p := passing(t)
		p.vmgenid = func() (bool, bool, error) { return tc.vm, tc.bound, tc.err }
		if r := p.run(t.Context()); !r.OK() || (len(r.Warnings) != 0) != tc.warn {
			t.Errorf("vm %t bound %t err %v: ok %t, warnings %q", tc.vm, tc.bound, tc.err, r.OK(), r.Warnings)
		}
	}
}

// TestBoundSocketOutlivesTheDumps checks that the bound socket is closed
// only after both dumps, which must see it.
func TestBoundSocketOutlivesTheDumps(t *testing.T) {
	p := passing(t)
	closed := false
	dump := p.dump
	p.dump = func(ctx context.Context, proto sockdiag.Proto) (sockdiag.Dump, error) {
		if closed {
			t.Errorf("dump of %v after the bound socket was closed", proto)
		}
		return dump(ctx, proto)
	}
	p.boundTCP = func() (uint64, func(), error) { return boundSocket.Inode, func() { closed = true }, nil }
	if r := p.run(t.Context()); !r.OK() || !closed {
		t.Errorf("ok %t, closed %t", r.OK(), closed)
	}
}

func TestNamespaceAccessNeedsPrivilege(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}
	if err := namespaceAccess(); err == nil {
		t.Fatal("read another user's namespace without privilege")
	}
}

// TestNamespaceAccessReadsTheChild runs the check on a stopped child of
// the test's own user, which needs no privilege, and kills it after.
func TestNamespaceAccessReadsTheChild(t *testing.T) {
	oldStart, oldStat := startStopped, statPath
	t.Cleanup(func() { startStopped, statPath = oldStart, oldStat })
	var pid int
	startStopped = func() (*exec.Cmd, error) {
		cmd := exec.Command("/proc/self/exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true, Pdeathsig: syscall.SIGKILL}
		err := cmd.Start()
		if err == nil {
			pid = cmd.Process.Pid
		}
		return cmd, err
	}
	if err := namespaceAccess(); err != nil {
		t.Fatalf("own child: %v", err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("child %d left behind: %v", pid, err)
	}
	statPath = func(string) error { return syscall.EACCES }
	if err := namespaceAccess(); !errors.Is(err, syscall.EACCES) {
		t.Errorf("unreadable namespace: %v", err)
	}
}

func TestBoundTCPSeenOnThisKernel(t *testing.T) {
	if os.Getenv("CI") != "true" {
		for _, m := range []string{"inet_diag", "tcp_diag"} {
			if _, err := os.Stat("/sys/module/" + m); err != nil {
				t.Skipf("kernel module %s is not loaded: %v", m, err)
			}
		}
	}
	ino, closeFn, err := boundTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	d, err := sockdiag.Read(t.Context(), sockdiag.TCP)
	if err := boundSeen(d, complete(d, err), ino); err != nil {
		t.Fatal(err)
	}
}

func TestBoundSeenMissing(t *testing.T) {
	d := sockdiag.Dump{Complete: true, Sockets: []sockdiag.Socket{{Proto: sockdiag.TCP, Inode: 5}}}
	if err := boundSeen(d, nil, 5); err != nil {
		t.Errorf("present: %v", err)
	}
	if err := boundSeen(d, nil, 6); err == nil {
		t.Error("an inode missing from the dump")
	}
	if err := boundSeen(d, errors.New("EPERM"), 5); err == nil {
		t.Error("a failed dump")
	}
	if err := complete(sockdiag.Dump{}, nil); err == nil {
		t.Error("an incomplete dump without an error")
	}
}
