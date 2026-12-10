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

package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/state"
)

// TestMain serves `state`, as run does: the node verifies state.db in a
// child process of this binary.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "state" {
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// A node that cannot start says why in the termination log.
func TestRefusalInTerminationLog(t *testing.T) {
	dir := t.TempDir()
	// Another machine's state.db.
	if err := state.CreateDB(dir, "0b8e1c55-6f8e-4a53-9a0d-1f2e3d4c5b6a"); err != nil {
		t.Fatal(err)
	}
	terminationLog = filepath.Join(t.TempDir(), "termination-log")
	newHost = func(_ string, n *node.Node) (node.Config, error) {
		n.Boottime = func() int64 { return 1 }
		return node.Config{StateDir: dir, Socket: fmt.Sprintf("@dra-voip-node-test-%d-%s", os.Getpid(), t.Name()),
			MachineUUID: "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22"}, nil
	}
	var stderr bytes.Buffer
	code := run([]string{"--node-name=worker-a", "--witness-source=none", "--managed-namespaces=voip-demo"}, &bytes.Buffer{}, &stderr)
	msg, err := os.ReadFile(terminationLog)
	if code != 1 || err != nil || !strings.Contains(string(msg), state.DBName+": foreign") {
		t.Errorf("run = %d, termination log %q, %v; want 1 and the reason", code, msg, err)
	}
}

// A /readyz port that another socket holds stops the start with an error
// that names the socket's address, user and inode.
func TestListenReadyzNamesHolder(t *testing.T) {
	if os.Getenv("CI") != "true" {
		for _, m := range []string{"inet_diag", "tcp_diag"} {
			if _, err := os.Stat("/sys/module/" + m); err != nil {
				t.Skipf("kernel module %s is not loaded: %v", m, err)
			}
		}
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	addr := held.Addr().(*net.TCPAddr).AddrPort()
	l, err := listenReadyz(addr)
	if err == nil {
		_ = l.Close()
		t.Fatalf("listen on %v succeeded while it was held", addr)
	}
	want := fmt.Sprintf("%v of uid %d", addr, os.Getuid())
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), want) {
		t.Errorf("error %q, want it to name %s", err, want)
	}
}
