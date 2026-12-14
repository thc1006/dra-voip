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

package g0a

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestF05 runs both F05 variants as G0a calls with SRTP on both legs:
// relay-1 must drop the SRTP under a wrong key, and ua-b must refuse the
// replayed SRTP that relay-1 passes on.
func TestF05(t *testing.T) {
	useProc(t, "/proc")
	if err := CheckMemory(); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	bins := Bins{Injector: filepath.Join(t.TempDir(), "injector")}
	build := exec.Command("go", "build", "-o", bins.Injector, "../cmd/injector")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	topo := topology.G0a()
	c := Call{"ua-a", "ua-b", 20 * time.Second}
	for _, tc := range []struct {
		variant, file, want string
	}{
		{wrongKeyID, filepath.Join("logs", containerName(topo, "relay-1")+".log"), "Discarded invalid SRTP packet: authentication failed"},
		{replayID, "ua-b/out/pjsua.log", "err=replay check failed"},
	} {
		dir := filepath.Join(t.TempDir(), "run")
		s, err := RunItem(t.Context(), rt, TcpdumpFor(rt), dir, NewRunID(), c, bins, "F05", tc.variant, 1)
		if err != nil {
			t.Errorf("%s: %v", tc.variant, err)
		}
		if in := s.Call.Injections; len(in) != 1 || !in[0].Observed {
			t.Errorf("%s: injections %+v, want one observed", tc.variant, in)
		}
		b, err := os.ReadFile(filepath.Join(dir, tc.file))
		if err != nil || !strings.Contains(string(b), tc.want) {
			t.Errorf("%s: %s has no %q: %v", tc.variant, tc.file, tc.want, err)
		}
		// Both UAs sent and got SRTP of the profile's suite.
		for _, ua := range []string{c.Caller, c.Callee} {
			b, _ := os.ReadFile(filepath.Join(dir, ua, "out/pjsua.log"))
			for _, w := range []string{"TX: AES_CM_128_HMAC_SHA1_80 key=", "RX: AES_CM_128_HMAC_SHA1_80 key="} {
				if !strings.Contains(string(b), w) {
					t.Errorf("%s: %s's log has no %q", tc.variant, ua, w)
				}
			}
		}
		t.Logf("%s: run directory %s", tc.variant, dir)
	}
}
