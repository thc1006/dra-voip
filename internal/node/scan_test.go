//go:build linux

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

package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// childSocket starts a child process that alone holds a UDP socket, as
// RTPengine holds the media sockets of its relay, and returns the
// child and the socket's inode.
func childSocket(t *testing.T) (*exec.Cmd, uint64) {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.File()
	_ = c.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	cmd := sleeper(t, f)
	testProcs(t, cmd.Process.Pid)
	return cmd, st.Ino
}

// selfPIDNS returns the inode of this process's PID namespace.
func selfPIDNS(t *testing.T) uint64 {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat("/proc/self/ns/pid", &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino
}

// noProcs is procRoot outside testProcs: the package's directory, which
// names no process.
const noProcs = "."

// testProcs points socketOwners, for the rest of the test, at a directory
// of links to /proc/<pid>, adds pids to it and returns it. A test user can
// read only the fds of its own processes, and not of a dead child before
// it is reaped. A test that adds pids while a node runs calls it before the
// node starts too, since the node reads procRoot.
func testProcs(t *testing.T, pids ...int) string {
	t.Helper()
	if procRoot == noProcs {
		setVar(t, &procRoot, t.TempDir())
	}
	for _, pid := range pids {
		err := os.Symlink(fmt.Sprintf("/proc/%d", pid), fmt.Sprintf("%s/%d", procRoot, pid))
		if err != nil && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	return procRoot
}

func TestSocketOwners(t *testing.T) {
	own := ownSocket(t)
	child, held := childSocket(t)
	const nobody = 1 << 60
	owners, err := socketOwners([]uint64{own, held, nobody})
	if err != nil {
		t.Fatal(err)
	}
	ns := selfPIDNS(t)
	for _, c := range []struct {
		name  string
		inode uint64
		want  []owner
	}{
		{"this process's", own, []owner{{os.Getpid(), ns}}},
		{"the child's alone", held, []owner{{child.Process.Pid, ns}}},
		{"no one's", nobody, nil},
	} {
		if got := owners[c.inode]; !slices.Equal(got, c.want) {
			t.Errorf("%s socket: owners %v, want %v", c.name, got, c.want)
		}
	}
}

// A process whose fds or PID namespace cannot be read fails the walk,
// while one that has ended is left out.
// unreadableProc adds to the test's /proc a process whose fds cannot be
// listed. As pid 1 it comes first in the walk.
func unreadableProc(t *testing.T) {
	t.Helper()
	root := testProcs(t)
	if err := os.Mkdir(root+"/1", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/1/fd", nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSocketOwnersUnreadable(t *testing.T) {
	own := ownSocket(t)
	self := []owner{{os.Getpid(), selfPIDNS(t)}}
	for _, c := range []struct {
		name string
		make func(root string) error
		want string
	}{
		{"fd not a directory", func(root string) error { return os.WriteFile(root+"/1/fd", nil, 0o600) }, "/1/fd: not a directory"},
		{"fd not a link", func(root string) error {
			if err := os.Mkdir(root+"/1/fd", 0o700); err != nil {
				return err
			}
			return os.WriteFile(root+"/1/fd/3", nil, 0o600)
		}, "/1/fd/3: invalid argument"},
		{"PID namespace not readable", func(root string) error {
			if err := os.Mkdir(root+"/1/fd", 0o700); err != nil {
				return err
			}
			return os.Symlink(fmt.Sprintf("socket:[%d]", own), root+"/1/fd/3")
		}, "/1/ns/pid: no such file or directory"},
		// One fd that cannot be read: the process is still found holding
		// the socket, and the error is reported.
		{"one fd not a link", func(root string) error {
			if err := os.MkdirAll(root+"/1/ns", 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(root+"/1/ns/pid", nil, 0o600); err != nil {
				return err
			}
			if err := os.Mkdir(root+"/1/fd", 0o700); err != nil {
				return err
			}
			if err := os.Symlink(fmt.Sprintf("socket:[%d]", own), root+"/1/fd/3"); err != nil {
				return err
			}
			return os.WriteFile(root+"/1/fd/4", nil, 0o600)
		}, "/1/fd/4: invalid argument"},
		// A link to a /proc/<pid> that is gone, as when the process ends
		// after the walk lists it.
		{"ended", func(root string) error {
			if err := os.Remove(root + "/1"); err != nil {
				return err
			}
			return os.Symlink(root+"/gone", root+"/1")
		}, ""},
	} {
		root := testProcs(t)
		if err := os.RemoveAll(root + "/1"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(root+"/1", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := c.make(root); err != nil {
			t.Fatal(err)
		}
		// This process is found beside the one that is not read.
		owners, err := socketOwners([]uint64{own})
		if got := fmt.Sprint(err); (c.want == "" && err != nil) || (c.want != "" && !strings.HasSuffix(got, c.want)) {
			t.Errorf("%s: error %v, want one ending in %q", c.name, err, c.want)
		}
		want := self
		if c.name == "one fd not a link" {
			var st unix.Stat_t
			if err := unix.Stat(root+"/1/ns/pid", &st); err != nil {
				t.Fatal(err)
			}
			want = append([]owner{{1, st.Ino}}, self...)
		}
		if !slices.Equal(owners[own], want) {
			t.Errorf("%s: owners %v, want %v", c.name, owners[own], want)
		}
	}
}

// A process that ends after the walk read its fds holds nothing, also
// when one of its fds or its PID namespace could not be read.
func TestSocketOwnersEndedMidWalk(t *testing.T) {
	own := ownSocket(t)
	root := testProcs(t)
	real := ended
	setVar(t, &ended, func(dir string) bool { return dir == root+"/1/" || real(dir) })
	for _, c := range []struct {
		name string
		make func() error
	}{
		{"an fd not a link", func() error { return os.WriteFile(root+"/1/fd/3", nil, 0o600) }},
		{"its socket held, no PID namespace", func() error { return os.Symlink(fmt.Sprintf("socket:[%d]", own), root+"/1/fd/3") }},
	} {
		if err := os.RemoveAll(root + "/1"); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(root+"/1/fd", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := c.make(); err != nil {
			t.Fatal(err)
		}
		owners, err := socketOwners([]uint64{own})
		if want := []owner{{os.Getpid(), selfPIDNS(t)}}; err != nil || !slices.Equal(owners[own], want) {
			t.Errorf("%s: owners %v, %v; want %v and no error", c.name, owners[own], err, want)
		}
	}
}

// Two periodic rounds, and a scan between them, with testBlock in a state
// and the sockets of the case on its ports: the relay's own, as RTPengine's
// on media and relayBackend, stay; any other moves the block to Quarantined.
func TestScanSockets(t *testing.T) {
	for _, unread := range []bool{false, true} {
		scanSockets(t, unread)
	}
}

// scanSockets is TestScanSockets, with a process beside the holders that
// cannot be read when unread: each scan that walks the processes fails,
// but judges as without it.
func scanSockets(t *testing.T, unread bool) {
	ns := selfPIDNS(t)
	_, rtpengine := childSocket(t)
	own := ownSocket(t)
	const nobody = 1 << 60
	udp := func(addr string, inode uint64) sockdiag.Socket {
		return sockdiag.Socket{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort(addr), Inode: inode}
	}
	notPod := &proc.CallerError{Check: proc.FailCgroup, Err: errors.New("another Pod")}
	if unread {
		unreadableProc(t)
	}
	for _, c := range []struct {
		name    string
		state   string
		relayNS uint64 // the relay's PID namespace, from Starting on
		caller  error  // of the caller check, in Prepared
		sockets []sockdiag.Socket
		want    [2]string // after each round
	}{
		{"the relay's child on media and relayBackend", "Starting", ns, nil, []sockdiag.Socket{udp("10.77.0.11:20000", rtpengine),
			udp("10.77.0.11:25001", own), {Proto: sockdiag.TCP, Local: netip.MustParseAddrPort("127.0.0.1:26001"), Inode: rtpengine}},
			[2]string{"Starting", "Starting"}},
		{"another PID namespace on media", "Starting", 1, nil, []sockdiag.Socket{udp("0.0.0.0:20255", rtpengine)},
			[2]string{"Quarantined", "Quarantined"}},
		{"no holder", "Starting", ns, nil, []sockdiag.Socket{udp("10.77.0.11:20000", nobody)}, [2]string{"Starting", "Quarantined"}},
		// A relay found ended on a rewatch has no PID namespace, and
		// WatchEpochs ends its epoch: the scan leaves its block alone.
		{"a relay without a PID namespace", "Starting", 0, nil, []sockdiag.Socket{udp("10.77.0.11:20000", nobody),
			udp("10.77.0.11:25001", own)}, [2]string{"Starting", "Starting"}},
		{"the Pod's relay on gateIngress", "Prepared", 0, nil, []sockdiag.Socket{udp("10.77.0.11:25001", own)}, [2]string{"Prepared", "Prepared"}},
		{"another Pod on gateIngress", "Prepared", 0, notPod, []sockdiag.Socket{udp("10.77.0.11:25001", own)},
			[2]string{"Quarantined", "Quarantined"}},
		{"two sockets on gateIngress", "Prepared", 0, nil, []sockdiag.Socket{udp("10.77.0.11:25001", own), udp("0.0.0.0:25001", rtpengine)},
			[2]string{"Quarantined", "Quarantined"}},
		{"media while Prepared", "Prepared", 0, nil, []sockdiag.Socket{udp("10.77.0.11:20001", own)}, [2]string{"Quarantined", "Quarantined"}},
		{"gateIngress while Cooling", "Cooling", 0, nil, []sockdiag.Socket{udp("10.77.0.11:25001", own)}, [2]string{"Quarantined", "Quarantined"}},
	} {
		tn := newTestNode(t)
		switch c.state {
		case "Prepared":
			tn.mustPrepare(t)
		case "Starting":
			// Not this process: a quarantine kills the relay.
			relay := sleeper(t)
			tn.Caller = func(int, int, string) (proc.Identity, error) {
				return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID, PIDNamespace: c.relayNS}, nil
			}
			alive := true
			tn.started(t, &alive)
		case "Cooling":
			tn.cooling(t, 0)
		}
		tn.Caller = func(int, int, string) (proc.Identity, error) { return proc.Identity{}, c.caller }
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true}, sockdiag.TCP: {Complete: true}}
		for _, s := range c.sockets {
			d := tn.dumps[s.Proto]
			d.Sockets = append(d.Sockets, s)
			tn.dumps[s.Proto] = d
		}
		now := int64(1)
		tn.Monotonic = func() int64 { return now }
		for round, want := range c.want {
			if round == 1 {
				// A scan sooner than a round after the first judges nothing more.
				now += int64(3900 * time.Millisecond)
				if err := tn.ScanSockets(context.Background()); err != nil && !unread || tn.block(t).State != c.want[0] {
					t.Errorf("%s, unread %t, early scan: %v, block %s, want %s", c.name, unread, err, tn.block(t).State, c.want[0])
				}
				now = 1 + int64(4900*time.Millisecond)
			}
			err := tn.ScanSockets(context.Background())
			// Only the walk fails, and in round 1 it walks.
			ok := err == nil || unread && strings.Contains(err.Error(), "/1/fd: not a directory")
			if !ok || unread && round == 0 && err == nil || tn.block(t).State != want {
				t.Errorf("%s, unread %t, round %d: %v, block %s, want %s", c.name, unread, round+1, err, tn.block(t).State, want)
			}
		}
		if r := tn.reason(t); c.want[1] == "Quarantined" && r != "ForeignSocket" {
			t.Errorf("%s: reason %q, want ForeignSocket", c.name, r)
		}
	}
}

// An incomplete dump leaves the blocks as they are and fails the scan.
func TestScanIncomplete(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	for _, c := range []struct {
		proto sockdiag.Proto
		local string
	}{{sockdiag.UDP, "10.77.0.11:20000"}, {sockdiag.TCP, "127.0.0.1:26001"}} {
		shown := sockdiag.Socket{Proto: c.proto, Local: netip.MustParseAddrPort(c.local), Inode: 1 << 60}
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{c.proto: {Sockets: []sockdiag.Socket{shown}}}
		err := tn.ScanSockets(t.Context())
		if err == nil || !strings.Contains(err.Error(), "scan incomplete") || tn.block(t).State != "Prepared" {
			t.Errorf("%s: %v, block %s; want an incomplete scan and Prepared", c.local, err, tn.block(t).State)
		}
	}
}

// A scan that cannot list the processes judges no socket: a socket
// without a holder does not move the block to Quarantined.
func TestScanProcsUnlisted(t *testing.T) {
	tn := newTestNode(t)
	relay := sleeper(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID, PIDNamespace: selfPIDNS(t)}, nil
	}
	alive := true
	tn.started(t, &alive)
	procRoot = testProcs(t) + "/gone"
	nobody := sockdiag.Socket{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:20000"), Inode: 1 << 60}
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{nobody}}}
	for round := range 2 {
		if err := tn.ScanSockets(t.Context()); !errors.Is(err, fs.ErrNotExist) || tn.block(t).State != "Starting" {
			t.Errorf("round %d: %v, block %s; want a missing /proc and Starting", round+1, err, tn.block(t).State)
		}
	}
}

// A relay of this boot watched again after a restart has its PID namespace
// back, so the scan judges the sockets of its block: one that no process
// holds for unownedTime moves the block to Quarantined.
func TestScanAfterRewatch(t *testing.T) {
	tn := newTestNode(t)
	// Not this process: a quarantine kills the relay.
	relay := sleeper(t)
	ns := selfPIDNS(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID, PIDNamespace: ns}, nil
	}
	alive := true
	epoch := tn.started(t, &alive)
	tn.relays = nil
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := tn.relays[epoch].PIDNamespace; got != ns {
		t.Errorf("relay watched again in PID namespace %d, want %d", got, ns)
	}
	nobody := sockdiag.Socket{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:20000"), Inode: 1 << 60}
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{nobody}}}
	now := int64(1)
	tn.Monotonic = func() int64 { return now }
	for round, want := range []string{"Starting", "Quarantined"} {
		if err := tn.ScanSockets(t.Context()); err != nil || tn.block(t).State != want {
			t.Errorf("round %d: %v, block %s, want %s", round+1, err, tn.block(t).State, want)
		}
		now += int64(5 * time.Second)
	}
}

// A relay that cannot be checked fails the rewatch.
func TestRewatchUnchecked(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	tn.started(t, &alive)
	tn.relays = nil
	unread := errors.New("stat not read")
	tn.Alive = func(proc.Identity) (bool, error) { return false, unread }
	if err := tn.rewatch(t.Context()); !errors.Is(err, unread) {
		t.Errorf("rewatch: %v, want %v", err, unread)
	}
}

// withPIDNamespace keeps the PID namespace only for a process that still
// runs as the identity names; a relay that has ended is no error.
func TestWithPIDNamespace(t *testing.T) {
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	running := sleeper(t)
	ns := selfPIDNS(t)
	for _, c := range []struct {
		name  string
		pid   int
		alive bool
		want  uint64
	}{
		{"running", running.Process.Pid, true, ns},
		{"another process now", running.Process.Pid, false, 0},
		{"no process", ended.Process.Pid, true, 0},
	} {
		n := &Node{Alive: func(proc.Identity) (bool, error) { return c.alive, nil }}
		id, err := n.withPIDNamespace(proc.Identity{PID: c.pid, StartTicks: 7, BootID: testUID})
		if err != nil || id.PIDNamespace != c.want {
			t.Errorf("%s: namespace %d, %v; want %d", c.name, id.PIDNamespace, err, c.want)
		}
	}
}

// A scan records the sockets on a block's ports, with their holders' PID
// namespaces, when they differ from the last scan's.
func TestScanSocketSetEvents(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	ns, own := selfPIDNS(t), ownSocket(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) { return proc.Identity{}, nil }
	gate := gateDump("10.77.0.11:25001", own)
	sets := func() []string {
		var out []string
		for line := range strings.Lines(tn.log.String()) {
			if _, data, ok := strings.Cut(line, `"kind":"socket-set","data":`); ok {
				out = append(out, strings.TrimSpace(data))
			}
		}
		return out
	}
	for _, d := range []sockdiag.Dump{gate, gate, {Complete: true}} {
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: d}
		if err := tn.ScanSockets(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	held := fmt.Sprintf(`{"block":%q,"sockets":[{"proto":1,"local":"10.77.0.11:25001","inode":%d,"pidNSs":[%d]}]}}`, testBlock, own, ns)
	want := []string{held, fmt.Sprintf(`{"block":%q,"sockets":[]}}`, testBlock)}
	if got := sets(); !slices.Equal(got, want) {
		t.Errorf("socket-set events %q, want %q", got, want)
	}
}
