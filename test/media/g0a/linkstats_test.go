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
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func linkStats(dropped string) string {
	return `[{"ifname":"podman4","stats64":{"rx":{"dropped":0},"tx":{"dropped":` + dropped + `}}}]` + "\n"
}

func TestTxDropped(t *testing.T) {
	if n, err := txDropped([]byte(linkStats("7"))); n != 7 || err != nil {
		t.Errorf("txDropped = %d, %v; want 7", n, err)
	}
	for _, b := range []string{`[{"ifname":"podman4"}]`, `[{"stats64":{"tx":{}}}]`, `[]`, linkStats("1")[:20], `{"error": "x"}`} {
		if _, err := txDropped([]byte(b)); err == nil {
			t.Errorf("txDropped(%q) took it", b)
		}
	}
	rt, host := dockerHost(func([]string) (string, error) { return linkStats("3"), nil })
	s := &session{rt: rt, dir: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(s.dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.recordLinkStats(t.Context(), "br-1", linkStatsFiles[0]); err != nil || strings.Join(*host, "\n") != "ip -s -j link show br-1" {
		t.Errorf("recordLinkStats on docker = %v; host calls %q", err, *host)
	}
}

func TestRunM01LinkStats(t *testing.T) {
	var n atomic.Int32
	f := m01Host(t).on("unshare --rootless-netns ip -s -j link show podman9", func([]string) (string, string, error) {
		if n.Add(1) == 1 {
			return linkStats("12"), "", nil
		}
		return "", "", exit(125)
	})
	dir := runDir(t)
	// A failed read is recorded and leaves the run alone.
	if err := runM01(t.Context(), m01Deps(t, f), dir, "r1", m01); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, linkStatsFiles[0])); err != nil || string(b) != linkStats("12") {
		t.Errorf("%s = %q, %v", linkStatsFiles[0], b, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, linkStatsFiles[1]))
	if err != nil || !strings.HasPrefix(string(b), `{"error":"ip -s -j link show podman9: `) {
		t.Errorf("%s = %q, %v", linkStatsFiles[1], b, err)
	}
	// Right after the capture starts, and after it stops while the bridge
	// is still there.
	var got []string
	for _, c := range f.calls() {
		for _, p := range []string{"capture start", "unshare --rootless-netns ip -s -j link show", "capture stop", "rm -f dravoip-g0a-relay-1"} {
			if strings.HasPrefix(c, p) {
				got = append(got, p)
			}
		}
	}
	want := []string{"capture start", "unshare --rootless-netns ip -s -j link show", "capture stop",
		"unshare --rootless-netns ip -s -j link show", "rm -f dravoip-g0a-relay-1"}
	if !slices.Equal(got, want) {
		t.Errorf("calls in order %q, want %q", got, want)
	}

	checks := map[string]Check{}
	for _, c := range Analyze(dir, topology.G0a(), m01) {
		checks[c.Name] = c
	}
	if c := checks["link-stats"]; c.Err == nil || !strings.Contains(c.Err.Error(), linkStatsFiles[1]) || !strings.Contains(c.Err.Error(), "podman9") {
		t.Errorf("link-stats check %+v", c)
	}
	s := captureSession()
	ev := evidenceRunDir(t)
	writeFile(t, ev, linkStatsFiles[1], string(b))
	if r := evidence(t, ev, s); len(r.Captures) != 1 || r.Captures[0].TxDropped != nil {
		t.Errorf("captures %+v, want one without txDropped", r.Captures)
	}
	writeFile(t, ev, linkStatsFiles[1], linkStats("15"))
	r := evidence(t, ev, s)
	if len(r.Captures) != 1 || r.Captures[0].TxDropped == nil ||
		*r.Captures[0].TxDropped != (runjson.TxDropped{Before: 12, After: 15, Stats: "bridge-link-stats-before"}) {
		t.Errorf("captures %+v", r.Captures)
	}
	if c := linkStatsCheck(ev); c.Err != nil || c.Detail != "bridge tx_dropped 12 before, 15 after" {
		t.Errorf("link-stats check %+v", c)
	}
}
