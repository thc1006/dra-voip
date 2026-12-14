//go:build dravoip_faults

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

package relay

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
)

// The fault points stay quiet unless a test writes faults.json.
func init() { fault.Dir = "/nonexistent/dravoip-relay-test" }

// A request whose journal record does not reach the disk is never sent,
// and the gate ends.
func TestEpochGateJournalSyncFails(t *testing.T) {
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	faults := `[{"point":"` + fault.JournalSync + `","action":"error","count":1,"errno":5}]`
	if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 1)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	if _, err := k.WriteTo(encodeNG("k1", testOffer), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "journal") {
			t.Errorf("gate ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gate went on")
	}
	if len(got) != 0 {
		t.Errorf("backend got %q", <-got)
	}
	// The journal that failed takes no termination either.
	if err := eg.terminate(errors.New("gate: journal")); err == nil || !strings.Contains(err.Error(), "journal") {
		t.Errorf("terminate after the failure: %v", err)
	}
}
