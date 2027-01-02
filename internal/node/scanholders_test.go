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
	"errors"
	"net"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// sharedSocket starts two sleepers that hold one new UDP socket, and
// returns them with the socket's inode.
func sharedSocket(t *testing.T) (one, two *exec.Cmd, inode uint64) {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.File()
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	err = unix.Fstat(int(f.Fd()), &st)
	one, two = sleeper(t, f), sleeper(t, f)
	testProcs(t, one.Process.Pid, two.Process.Pid)
	if err = errors.Join(err, f.Close(), c.Close()); err != nil {
		t.Fatal(err)
	}
	return one, two, st.Ino
}

// A socket on gateIngress that two processes hold is foreign while either
// of them is not the Pod's.
func TestScanEveryHolder(t *testing.T) {
	first, second, inode := sharedSocket(t)
	for _, foreign := range []*exec.Cmd{first, second} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.Caller = func(_, pid int, _ string) (proc.Identity, error) {
			if pid == foreign.Process.Pid {
				return proc.Identity{}, &proc.CallerError{Check: proc.FailCgroup}
			}
			return proc.Identity{}, nil
		}
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", inode)}
		if err := tn.ScanSockets(t.Context()); err != nil || tn.block(t).State != "Quarantined" {
			t.Errorf("ScanSockets: %v, block %s; want Quarantined", err, tn.block(t).State)
		}
	}
}

// The periodic scan judges each socket on a block's ports: one without a
// holder is found beside the relay's own.
func TestScanEverySocket(t *testing.T) {
	tn, relay := startedRelay(t)
	tn.watch(testBlock, tn.block(t).Epoch, proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID, PIDNamespace: selfPIDNS(t)})
	_, own := childSocket(t)
	d := gateDump("10.77.0.11:20000", own)
	d.Sockets = append(d.Sockets, gateDump("10.77.0.11:20001", 1<<60).Sockets...)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: d}
	now := int64(1)
	tn.Monotonic = func() int64 { return now }
	for round, want := range []string{"Starting", "Quarantined"} {
		if err := tn.ScanSockets(t.Context()); err != nil || tn.block(t).State != want {
			t.Errorf("round %d: %v, block %s, want %s", round+1, err, tn.block(t).State, want)
		}
		now += int64(5 * time.Second)
	}
}

// A process that holds two sockets is an owner of both.
func TestSocketOwnersOfTwo(t *testing.T) {
	inodes := []uint64{ownSocket(t), ownSocket(t)}
	owners, err := socketOwners(inodes)
	if err != nil {
		t.Fatal(err)
	}
	for _, inode := range inodes {
		if len(owners[inode]) != 1 {
			t.Errorf("socket %d: owners %+v, want this process", inode, owners[inode])
		}
	}
}

// Isolation kills every process on the blocks' gateIngress: each holder of
// one socket, and the holders of others on the same port and the next.
func TestIsolateKillsEveryHolder(t *testing.T) {
	tn, _ := startTwo(t)
	one, two, shared := sharedSocket(t)
	three, second := heldSocket(t)
	four, other := heldSocket(t)
	d := gateDump("10.77.0.11:25001", shared)
	d.Sockets = append(d.Sockets, gateDump("10.77.0.11:25001", second).Sockets...)
	d.Sockets = append(d.Sockets, gateDump("10.77.0.11:25002", other).Sockets...)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: d}
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{testPod}, nil })
	eo := tn.record()
	blocks, err := tn.toIsolate(eo)
	if err = errors.Join(err, tn.isolate(t.Context(), eo, blocks, 10)); err != nil {
		t.Fatal(err)
	}
	for _, relay := range []*exec.Cmd{one, two, three, four} {
		checkKilled(t, relay)
	}
}
