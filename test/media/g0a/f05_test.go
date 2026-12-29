//go:build g0a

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

package g0a_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestF05 runs both F05 variants as G0a calls with SRTP on both legs:
// relay-1 must drop the SRTP under a wrong key and count each packet of it
// as an error, and ua-b must refuse the replayed SRTP that relay-1 passes on.
func TestF05(t *testing.T) {
	old := g0a.ProcRoot
	g0a.ProcRoot = "/proc"
	t.Cleanup(func() { g0a.ProcRoot = old })
	if err := g0a.CheckMemory(); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	bins := g0a.Bins{Injector: filepath.Join(tools, "injector"), Ngquery: filepath.Join(tools, "ngquery")}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", tools, "../cmd/injector", "../cmd/ngquery")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	topo := topology.G0a()
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	// RTPengine rate-limits its log, so one line stands for all drops.
	for _, tc := range []struct {
		variant, file, want string
		count               int // of want in file, 0 for at least one
		calleeLacks         string
	}{
		{variant: g0a.WrongKeyID, file: "logs/dravoip-g0a-relay-1.log",
			want: "Discarded invalid SRTP packet: authentication failed", calleeLacks: "Failed to unprotect"},
		{variant: g0a.ReplayID, file: "ua-b/out/pjsua.log", want: "err=replay check failed", count: 50},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "run")
			s, err := g0a.RunItem(t.Context(), rt, g0a.TcpdumpFor(rt), dir, lab.NewRunID(), c, bins, "F05", tc.variant, 1, "", g0a.DefaultTone)
			if err != nil {
				t.Error(err)
			}
			if in := s.Call.Injections; len(in) != 1 || !in[0].Observed {
				t.Errorf("injections %+v, want one observed", in)
			}
			b, err := os.ReadFile(filepath.Join(dir, tc.file))
			if n := strings.Count(string(b), tc.want); err != nil || n == 0 || tc.count > 0 && n != tc.count {
				t.Errorf("%s has %d of %q, %v; want %d", tc.file, n, tc.want, err, max(tc.count, 1))
			}
			if tc.variant == g0a.WrongKeyID {
				refusalsCounted(t, dir, topo, c)
			}
			callee, _ := os.ReadFile(filepath.Join(dir, c.Callee, "out/pjsua.log"))
			if tc.calleeLacks != "" && strings.Contains(string(callee), tc.calleeLacks) {
				t.Errorf("%s's log has %q: a forged packet reached it", c.Callee, tc.calleeLacks)
			}
			// Both UAs sent and got SRTP of the profile's suite.
			for _, ua := range []string{c.Caller, c.Callee} {
				b, _ := os.ReadFile(filepath.Join(dir, ua, "out/pjsua.log"))
				for _, w := range []string{"TX: AES_CM_128_HMAC_SHA1_80 key=", "RX: AES_CM_128_HMAC_SHA1_80 key="} {
					if !strings.Contains(string(b), w) {
						t.Errorf("%s's log has no %q", ua, w)
					}
				}
			}
			t.Logf("run directory %s", dir)
		})
	}
}

// refusalsCounted checks that relay-1 counted each packet the injector sent
// in the run in dir as an error on its port for c's caller.
func refusalsCounted(t *testing.T, dir string, topo topology.Topology, c g0a.Call) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "injections", g0a.WrongKeyID+".readings.txt"))
	sent := strings.Count(string(b), "sent ")
	if err != nil || sent == 0 {
		t.Errorf("the injector sent %d packets, %v", sent, err)
	}
	udps, _, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	_, legs, whole := g0a.SIPCall(udps, topo, c)
	if err != nil || !whole {
		t.Fatalf("no SDP of the whole call in the capture: %v", err)
	}
	port := legs.RelayForCaller.Port()
	if n, err := offline.StreamErrors(filepath.Join(dir, g0a.QueryFile(c.Caller)), port); err != nil || n < int64(sent) {
		t.Errorf("relay-1 counted %d errors on port %d, %v; want one for each of %d packets", n, port, err, sent)
	}
}
