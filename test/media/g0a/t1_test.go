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
	"context"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestRunT1(t *testing.T) {
	modules(t, "nf_tables 1 0 - Live 0x0\n")
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, log := portBlockDeps(t, f, clk)
	t.Setenv("LISTING", `table inet dravoip {
	chain in {
		`+holdMatch+` counter packets 9 bytes 1800 drop comment "dravoip:unblock" # handle 4
	}
}`)
	// ua-a's prompt waits for the release: ua-a dials as it starts, and
	// the run sees its prompt only after the connect.
	var beforePrompt bool
	f.on("exec dravoip-g0a-ua-a grep", func([]string) (string, string, error) {
		for range 50 {
			if b, _ := os.ReadFile(log); strings.Contains(string(b), "inject unblock") {
				beforePrompt = true
				break
			}
			time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
		}
		return "", "", nil
	})
	dir := runDir(t)
	s, err := runT1(t.Context(), d, dir, "r1", m01, "/bin/nftclock", 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, "nft start run -i --rm --pull=never --name dravoip-g0a-nft-helper", "connected", "sleep 200ms", "call ended")
	callsInOrder(t, c, run("ua-b "), run("ua-a "), "call ended")
	if !beforePrompt {
		t.Error("the release waited for ua-a's prompt")
	}
	hold := "add rule inet dravoip in " + holdMatch + ` counter drop comment "dravoip:unblock"`
	release := "replace rule inet dravoip in handle 4 " + holdMatch + ` counter comment "dravoip:unblock"`
	b, _ := os.ReadFile(log)
	if want := "prep " + hold + "\nlist list table inet dravoip\ninject unblock " + release + "\n"; !strings.HasSuffix(string(b), want) {
		t.Errorf("nftclock got:\n%s\nwant it to end in:\n%s", b, want)
	}
	if len(s.Call.Injections) != 1 {
		t.Fatalf("injections %+v, want one", s.Call.Injections)
	}
	if in := s.Call.Injections[0]; !in.Observed || in.Kind != "unblock" || in.Rule != release || in.NFTCounter != nil {
		t.Errorf("injection %+v", in)
	}
	if len(s.Problems) > 0 {
		t.Errorf("problems %q", s.Problems)
	}
	// The release resets the hold's count, so run.json lists the readings
	// that have it.
	readings, err := os.ReadFile(filepath.Join(dir, "injections/unblock.readings.txt"))
	if before, _, ok := strings.Cut(string(readings), "\ninject unblock "); err != nil || !ok || !strings.Contains(before, `counter packets 9 bytes 1800 drop comment "dravoip:unblock"`) {
		t.Errorf("readings %v:\n%s\nwant the hold's count before its release", err, readings)
	}
	files, err := evidenceFiles(dir)
	if err != nil || !slices.ContainsFunc(files, func(f runjson.File) bool {
		return f.Path == "injections/unblock.readings.txt" && f.SHA256 == runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(readings)))
	}) {
		t.Errorf("evidence files %+v, %v; want the readings with their SHA-256", files, err)
	}
}

// TestRunT1CountsFromConnect has the run see the connect 1 s after it
// happened: the release is due already, so nothing sleeps.
func TestRunT1CountsFromConnect(t *testing.T) {
	modules(t, "nf_tables 1 0 - Live 0x0\n")
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, _ := portBlockDeps(t, f, clk)
	d.waitConnect = func(context.Context, string, netip.AddrPort, <-chan struct{}, time.Duration) (time.Time, error) {
		f.event("connected")
		return clk.now().Add(-time.Second), nil
	}
	t.Setenv("LISTING", `table inet dravoip {
	chain in {
		`+holdMatch+` counter packets 9 bytes 1800 drop comment "dravoip:unblock" # handle 4
	}
}`)
	if _, err := runT1(t.Context(), d, runDir(t), "r1", m01, "/bin/nftclock", 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if c := f.calls(); slices.Contains(c, "sleep 200ms") {
		t.Errorf("the release slept 200 ms after a connect 1 s ago: %q", c)
	}
}

func TestRunT1NoNFTables(t *testing.T) {
	modules(t, "")
	f := m01Host(t).on("version --format {{.Client.Version}}", fixed("5.4.2\n", nil))
	d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
	s, err := runT1(t.Context(), d, runDir(t), "r1", m01, "/bin/nftclock", 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "precondition/kernel-module: nf_tables not loaded") {
		t.Errorf("error %v, want nf_tables not loaded", err)
	}
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "network create") || strings.HasPrefix(c, "nft start") {
			t.Errorf("the run started: %q", c)
		}
	}
	if len(s.NotStarted) != 1 {
		t.Errorf("not started %q, want the missing module", s.NotStarted)
	}
}

func TestRunT1NoDelay(t *testing.T) {
	f := m01Host(t)
	s, err := runT1(t.Context(), m01Deps(t, f), runDir(t), "r1", m01, "/bin/nftclock", 0)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(f.calls(), func(c string) bool { return strings.HasPrefix(c, "nft start") }) || len(s.Call.Injections) > 0 {
		t.Errorf("a delay of 0 started nftclock or injected: %+v", s.Call.Injections)
	}
}

func TestT1Match(t *testing.T) {
	if got, err := t1Match(topology.G0a(), m01); err != nil || got != holdMatch {
		t.Errorf("t1Match = %q, %v; want %q", got, err, holdMatch)
	}
}
