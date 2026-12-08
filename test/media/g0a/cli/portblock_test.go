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

package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestPortblockUsage(t *testing.T) {
	called := fakePodman(t, "")
	out := filepath.Join(t.TempDir(), "run")
	for _, args := range [][]string{
		{"portblock"},
		{"portblock", "-out", out, "-duration", "20s"},
		{"portblock", "-out", out, "extra"},
	} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "g0run portblock (-out DIR | -out-root DIR)") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
	// No nftclock where the flag says: refused before podman is called.
	if code, _, stderr := run2("portblock", "-out", out, "-nftclock", filepath.Join(t.TempDir(), "none")); code != 1 || !strings.Contains(stderr, "none") {
		t.Errorf("missing nftclock: exit %d, stderr %q; want 1", code, stderr)
	}
	if _, err := os.Stat(called); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("podman was called: %v", err)
	}
}

func TestPortblockEvidence(t *testing.T) {
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {})
	bin := filepath.Join(t.TempDir(), "nftclock")
	if err := os.WriteFile(bin, []byte("static binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	inj := runjson.Injection{ID: "block", Kind: "port-block"}
	var gotBin string
	var c g0a.Call
	runPortBlock = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, call g0a.Call, nftclock string) (g0a.Session, error) {
		gotBin, c = nftclock, call
		s := g0a.Session{Call: g0a.CallRecord{Injections: []runjson.Injection{inj}}}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return s, err
		}
		return s, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	var in g0a.EvidenceInput
	fixture := evidence
	evidence = func(i g0a.EvidenceInput) (runjson.Run, error) {
		in = i
		return fixture(i)
	}
	t.Cleanup(func() { runPortBlock = g0a.RunPortBlock })
	t.Chdir(filepath.Dir(bin))
	var pcap string
	blockChecks = func(p string, _ topology.Topology, _ g0a.Call, injs []runjson.Injection) []g0a.Check {
		pcap = p
		return []g0a.Check{{Name: "inject block", Detail: fmt.Sprintf("%d injections", len(injs))}}
	}
	out := filepath.Join(t.TempDir(), "run")
	code, stdout, stderr := run2("portblock", "-out", out, "-nftclock", "nftclock")
	if code != 0 || !strings.Contains(stdout, "inject block") || !strings.Contains(stdout, "1 injections") ||
		!strings.Contains(stdout, "port block analysis") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and the block's check", code, stdout, stderr)
	}
	if pcap != filepath.Join(out, "capture/bridge.pcap") {
		t.Errorf("checked capture %q", pcap)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("static binary")))
	if !filepath.IsAbs(gotBin) || filepath.Base(gotBin) != "nftclock" || c != (g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}) {
		t.Errorf("RunPortBlock got nftclock %q and call %+v; want an absolute path and ua-a calling ua-b for 20s", gotBin, c)
	}
	if in.CaseID != "M20" || in.Variant != "port-block" || in.Tools["nftclock"] != sum || len(in.Injections) != 1 || in.Injections[0].ID != "block" {
		t.Errorf("evidence input %+v", in)
	}
}
