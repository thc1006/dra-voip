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
	"net"
	"net/netip"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// heldSocket starts a sleeper that alone holds a new UDP socket, and
// returns it with the socket's inode.
func heldSocket(t *testing.T) (*exec.Cmd, uint64) {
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
	cmd := sleeper(t, f)
	testProcs(t, cmd.Process.Pid)
	if err = errors.Join(err, f.Close(), c.Close()); err != nil {
		t.Fatal(err)
	}
	return cmd, st.Ino
}

// Isolation without a record kills, by the socket scan, the process on a
// block's gateIngress that passes the caller check for the one Pod its
// cgroup names; a holder of no Pod only gets logged.
func TestIsolateKillsHolder(t *testing.T) {
	tn := newStartNode(t)
	relay, a := heldSocket(t)
	other, b := heldSocket(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{
		{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001"), Inode: a},
		{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("0.0.0.0:25001"), Inode: b}}}}
	defer func(f func(int) ([]string, error)) { podUIDs = f }(podUIDs)
	podUIDs = func(pid int) ([]string, error) {
		if pid == relay.Process.Pid {
			return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil
		}
		return nil, nil
	}
	tn.api.put(v1alpha1.EndpointOwnershipStatus{Generation: 3, WriterIncarnation: 1})
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	err := relay.Wait()
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
	if err := other.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = other.Wait()
	if st, ok := other.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGTERM {
		t.Errorf("the other holder ended with %v, want SIGTERM", err)
	}
}

// A holder that only an incomplete answer shows is killed too.
func TestIsolateKillsShownHolder(t *testing.T) {
	tn := newTestNode(t)
	relay, inode := heldSocket(t)
	tn.DumpPorts = func(context.Context, sockdiag.Proto, netip.Addr, uint16, uint16) (sockdiag.Dump, error) {
		return sockdiag.Dump{Sockets: gateDump("10.77.0.11:25001", inode).Sockets}, nil
	}
	defer func(f func(int) ([]string, error)) { podUIDs = f }(podUIDs)
	podUIDs = func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil }
	gate := endpoint.Listener{Transport: "UDP", BindIP: netip.MustParseAddr("10.77.0.11"), Port: 25001}
	if err := tn.killHolders(t.Context(), []endpoint.Block{{GateIngress: gate}}); err != nil {
		t.Fatal(err)
	}
	// Ends a relay that was not killed.
	_ = relay.Process.Signal(syscall.SIGTERM)
	err := relay.Wait()
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}
