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
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// portBlockDeps is m01Deps on f with a fake nftclock whose commands go to
// the returned file, a connect at once, a fake clock and nf_tables loaded.
func portBlockDeps(t *testing.T, f *fake, clk *fakeClock) (deps, string) {
	modules(t, "nf_tables 1 0 - Live 0x0\n")
	t.Setenv("LISTING", `table inet dravoip {
	chain in {
		ip saddr 10.77.10.21 udp dport 20000-20255 counter packets 7 bytes 1400 drop comment "dravoip:block"
	}
}`)
	f.on("run --pull=never --name dravoip-g0a-inputs-nft-helper", fixed(tarOf(t, map[string]string{"sbom.txt": nftHelperSBOM}), nil))
	d := m01Deps(t, f)
	log := filepath.Join(t.TempDir(), "nftclock")
	d.rt.Attach = func(ctx context.Context, args ...string) *exec.Cmd {
		f.event("nft start " + strings.Join(args, " "))
		return exec.CommandContext(ctx, "sh", "-c", fakeNftclock, "sh", log)
	}
	d.now = clk.now
	d.sleep = func(d time.Duration) {
		f.event("sleep " + d.Round(100*time.Millisecond).String())
		clk.sleep(d)
	}
	d.waitConnect = func(context.Context, string, netip.AddrPort, <-chan struct{}, time.Duration) (time.Time, error) {
		f.event("connected")
		return clk.now(), nil
	}
	return d, log
}

func TestRunPortBlock(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, log := portBlockDeps(t, f, clk)
	dir := runDir(t)
	s, err := runPortBlock(t.Context(), d, dir, "r1", m01, "/bin/nftclock")
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, "image inspect --format {{.Id}} "+NftHelperImage, "run --pull=never --name dravoip-g0a-inputs-nft-helper",
		"network create", run("kamailio "), "logs dravoip-g0a-kamailio", "nft start run -i --rm --pull=never --name dravoip-g0a-nft-helper", run("ua-b "), run("ua-a "),
		"connected", "sleep 8s", "call ended", "wait dravoip-g0a-ua-b", "capture stop")
	argvHas(t, c, "nft start ", "--network container:dravoip-g0a-relay-1", "--cap-add NET_ADMIN",
		"-v /bin/nftclock:/usr/local/bin/nftclock:ro", " "+fakeID(NftHelperImage)+" nftclock")
	rule, _ := PortBlockRule(topology.G0a(), m01)
	b, _ := os.ReadFile(log)
	if want := "prep add table inet dravoip\nprep add chain inet dravoip in { type filter hook input priority 0; }\n" +
		"prep add chain inet dravoip out { type filter hook output priority 0; }\n" +
		"inject block " + rule + "\nlist list table inet dravoip\n"; string(b) != want {
		t.Errorf("nftclock got:\n%s\nwant:\n%s", b, want)
	}
	if len(s.Call.Injections) != 1 {
		t.Fatalf("injections %+v, want one", s.Call.Injections)
	}
	in := s.Call.Injections[0]
	if !in.Observed || in.Kind != "port-block" || in.Rule != rule || in.NFTCounter == nil || *in.NFTCounter != (runjson.NFTCounter{After: 7}) {
		t.Errorf("injection %+v", in)
	}
	if s.Call.Connect.IsZero() || s.Call.Connect.Location() != time.UTC {
		t.Errorf("connect %v, want a UTC time", s.Call.Connect)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "logs/dravoip-g0a-nft-helper.log")); err != nil || string(b) != "bye\n" {
		t.Errorf("nft-helper log %q, %v", b, err)
	}
	if !slices.ContainsFunc(s.Setup.Images, func(im Image) bool {
		return im.Name == "nft-helper" && im.ID == "sha256:"+fakeID(NftHelperImage) && im.Labels["dra-voip.sbom.sha256"] != ""
	}) {
		t.Errorf("images %+v lack the nft-helper", s.Setup.Images)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "images/nft-helper/sbom.txt")); err != nil || string(b) != nftHelperSBOM {
		t.Errorf("images/nft-helper/sbom.txt = %q, %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "images.txt")); !strings.Contains(string(b), NftHelperImage+" "+fakeID(NftHelperImage)+"\n") {
		t.Errorf("images.txt lacks the nft-helper:\n%s", b)
	}
	if len(s.Problems) > 0 {
		t.Errorf("problems %q", s.Problems)
	}
	if !slices.ContainsFunc(s.Setup.Containers, func(c Container) bool {
		return c.Name == "dravoip-g0a-nft-helper" && c.Image == "sha256:"+fakeID(NftHelperImage)
	}) {
		t.Errorf("containers %+v lack the nft-helper", s.Setup.Containers)
	}
}

func TestPortBlockRule(t *testing.T) {
	got, err := PortBlockRule(topology.G0a(), m01)
	want := `add rule inet dravoip in ip saddr 10.77.10.21 udp dport 20000-20255 counter drop comment "dravoip:block"`
	if err != nil || got != want {
		t.Errorf("PortBlockRule = %q, %v; want %q", got, err, want)
	}
	// relay-2's calls do not pass the nft-helper in relay-1.
	if _, err := PortBlockRule(topology.G0a(), Call{"ua-c", "ua-d", 20 * time.Second}); err == nil {
		t.Error("a call through relay-2: no error")
	}
}

func TestRunPortBlockCounterUnread(t *testing.T) {
	// The listing has no rule dravoip:block: the run goes on, with a problem
	// of its own, and the injection has no counter.
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, _ := portBlockDeps(t, f, clk)
	t.Setenv("LISTING", "table inet dravoip {\n}")
	s, err := runPortBlock(t.Context(), d, runDir(t), "r1", m01, "/bin/nftclock")
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(s.Call.Injections) != 1 || s.Call.Injections[0].NFTCounter != nil {
		t.Errorf("injections %+v, want one without a counter", s.Call.Injections)
	}
	if len(s.Problems) != 1 || !strings.Contains(s.Problems[0], "counter of injection block") ||
		!strings.Contains(s.Problems[0], "no rule dravoip:block") {
		t.Errorf("problems %q, want the unread counter", s.Problems)
	}
	if c := RunCheck(nil, s); c.Err == nil {
		t.Error("the run check passed a run whose counter was not read")
	}
}
