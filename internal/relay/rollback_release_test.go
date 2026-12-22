//go:build !dravoip_faults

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
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
)

// A release build never holds a rollback's reply, even with a faults.json
// that asks for it.
func TestRollbackReplyNotHeldInRelease(t *testing.T) {
	dir := t.TempDir()
	faults := `[{"point": "` + fault.GateRollbackReplyHeld + `", "call": "c1", "action": "delay", "delay": "3s", "count": 1}]`
	if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	fault.SetDir(dir)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "rollback": "d11:rolled-backi1e6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	ask(t, k, g, string(encodeNG("k1", testOffer)))
	start := time.Now()
	if reply := ask(t, k, g, string(encodeNG("k2", testRollback))); reply != "k2 d6:result2:oke" {
		t.Errorf("rollback: reply %q", reply)
	}
	if took := time.Since(start); took >= time.Second {
		t.Errorf("rollback answered in %v: its reply was held", took)
	}
}
