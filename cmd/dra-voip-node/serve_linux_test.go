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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/state"
)

// A node that cannot start says why in the termination log.
func TestRefusalInTerminationLog(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, state.NewDBName), nil, 0o600); err != nil {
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
	if code != 1 || err != nil || !strings.Contains(string(msg), state.NewDBName) {
		t.Errorf("run = %d, termination log %q, %v; want 1 and the reason", code, msg, err)
	}
}
