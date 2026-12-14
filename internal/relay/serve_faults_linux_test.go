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
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
)

// A termination record whose sync fails is part of the relay's error.
func TestServeTerminationSyncFails(t *testing.T) {
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	faults := `[{"point":"` + fault.JournalSync + `","action":"error","count":1,"errno":5}]`
	if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, conn, r := authorized(t)
	starts, done := serveGate(t, t.Context(), c, demoEndpoint(t), udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	// Nothing synced the journal before the termination.
	pid, _ := strconv.Atoi(strings.Fields(started(t, starts)[0])[0])
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, done); err == nil || !strings.HasPrefix(err.Error(), "rtpengine exited") || !strings.Contains(err.Error(), "termination record: journal: ") {
		t.Errorf("Serve: %v, want RTPengine's exit and the failed record", err)
	}
}
