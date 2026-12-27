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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// fakePodman puts a podman that prints out on every call, and leaves a
// file beside itself, alone on PATH. It sets the memory floor to 0 GiB, so
// the run does not stop on the host's MemAvailable.
func fakePodman(t *testing.T, out string) (called string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n: > \"$0.called\"\nprintf '%s\\n' '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv(g0a.MinAvailableVar, "0")
	return filepath.Join(bin, "podman.called")
}

func run2(args ...string) (code int, stdout, stderr string) {
	var o, e strings.Builder
	code = Run(args, &o, &e)
	return code, o.String(), e.String()
}

// relayImage and relayArgv are the -relay-image and -relay-argv of a run of
// -network; the image ID as podman prints it.
const relayImage, relayArgv = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", `["voip-relay","run","--demo-media"]`

// relayA and relayB are the relay flags of two relays on one node.
var (
	relayA = []string{"-relay", "10.89.1.3", "-relay-ng-port", "25002", "-relay-media", "20256-20511", "-relay-image", relayImage, "-relay-argv", relayArgv}
	relayB = []string{"-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", `["voip-relay","b"]`}
)

// twoRelays are the arguments of g0run m01 into out on a kind network, with
// relayA and the flags of a second relay.
func twoRelays(out string, second ...string) []string {
	return slices.Concat([]string{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24"}, relayA, second)
}

func TestUsage(t *testing.T) {
	called := fakePodman(t, "")
	out := filepath.Join(t.TempDir(), "run")
	used := t.TempDir()
	if err := os.WriteFile(filepath.Join(used, "keep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		nil,
		{"m02"},
		{"m01"},
		{"m01", "-out", out, "extra"},
		{"m01", "-out", out, "-duration", "abc"},
		{"m01", "-out", out, "-duration", "4s"},
		{"m01", "-out", out, "-duration", "20.5s"},
		{"m01", "-out", used},
		{"m01", "-out", out, "-out-root", t.TempDir()},
		{"m01", "-out", out, "-min-available", "lots"},
		{"m01", "-out", out, "-network", "dravoip-g1-demo"},
		{"m01", "-out", out, "-relay", "10.89.1.3"},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0", "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", relayArgv},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.205", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", relayArgv},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", "rtpengine", "-relay-argv", relayArgv},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", "rtpengine"},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", "[]"},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-image", relayImage, "-relay-argv", relayArgv},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "65536", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", relayArgv},
		{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000", "-relay-image", relayImage, "-relay-argv", relayArgv},
		{"portblock", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3"},
		twoRelays(out, slices.Concat(relayB, relayB)...),
		kubevoip(out, relayImage+"=ghcr.io/kubevoip/kubevoip-rtpengine@sha256:"+relayImage),
		kubevoip(out, relayImage+"=ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0"),
		kubevoip(out, relayImage+"=localhost/dra-voip/rtpengine:v1@sha256:"+relayImage),
		kubevoip(out, relayImage+"=ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:0123"),
		kubevoip(out, relayImage+"=docker.io/library/rtpengine:v1@sha256:"+relayImage),
		slices.Concat(kubevoip(out, relayImage+"=ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:"+relayImage), pulledRelay(relayImage+"=ghcr.io/kubevoip/kubevoip-rtpengine:v0.6.0@sha256:"+relayImage)),
		slices.Concat(kubevoip(out, relayImage+"=ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:"+relayImage), pulledRelay(otherImage+"=ghcr.io/other/kubevoip-rtpengine:v1@sha256:"+relayImage)),
		twoRelays(out, "-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-image", relayImage, "-relay-argv", relayArgv),
		twoRelays(out, "-relay", "10.89.1.3", "-relay-ng-port", "25002", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", relayArgv),
	} {
		code, _, stderr := run2(args...)
		if code != 2 || !strings.Contains(stderr, "usage: g0run m01 (-out DIR | -out-root DIR)") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
	if _, err := os.Stat(called); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("podman was called: %v", err)
	}
	if _, err := os.Stat(filepath.Join(used, "keep")); err != nil {
		t.Error(err)
	}
}

func TestDocker(t *testing.T) {
	called := fakePodman(t, "")
	docker := filepath.Join(filepath.Dir(called), "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\n: > \"$0.called\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONTAINER_RUNTIME", "docker")
	out := filepath.Join(t.TempDir(), "run")
	// The fake docker prints nothing, so the pjsua image has no flush patch
	// label and the preflight stops the run before it claims out.
	if code, _, stderr := run2("m01", "-out", out); code != 1 || !strings.Contains(stderr, "has no flush patch") {
		t.Errorf("exit %d, stderr %q; want 1 and no flush patch", code, stderr)
	}
	if _, err := os.Stat(docker + ".called"); err != nil {
		t.Errorf("docker was not called: %v", err)
	}
	for _, f := range []string{called, out} {
		if _, err := os.Stat(f); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v, want it missing", f, err)
		}
	}
}

func TestKindNetwork(t *testing.T) {
	fakeRun(t, nil, func() {})
	var got []topology.Topology
	run := runM01
	runM01 = func(ctx context.Context, rt *containers.Runtime, td g0a.Tcpdump, tp topology.Topology, dir, runID string, c g0a.Call, v kamailiocfg.Variant) (g0a.Session, error) {
		got = append(got, tp)
		return run(ctx, rt, td, tp, dir, runID, c, v)
	}
	record := evidence
	var relays []g0a.Container
	evidence = func(in g0a.EvidenceInput) (runjson.Run, error) {
		got, relays = append(got, in.Topology), in.RelaysOutside
		return record(in)
	}
	analyze = func(_ string, tp topology.Topology, _ g0a.Call) []g0a.Check {
		got = append(got, tp)
		return nil
	}
	code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run"),
		"-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.3", "-relay-ng-port", "16997", "-relay-media", "2722-3141",
		"-relay-image", relayImage, "-relay-argv", relayArgv)
	if code != 0 || len(got) != 3 {
		t.Fatalf("exit %d, stderr %q, %d topologies; want 0 and those of the run, run.json and the checks", code, stderr, len(got))
	}
	r := topology.Relay{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.89.1.3")}, SetID: 1, NGPort: 16997, MediaMin: 2722, MediaMax: 3141}
	for i, tp := range got {
		if tp.Network != "dravoip-g1-demo" || !tp.RelaysOutside || len(tp.Relays) != 1 || tp.Relays[0] != r {
			t.Errorf("%s: network %q, relays %v outside %v; want relay-1 at 10.89.1.3, NG 16997, media 2722-3141, outside dravoip-g1-demo",
				[]string{"run", "run.json", "checks"}[i], tp.Network, tp.Relays, tp.RelaysOutside)
		}
	}
	want := []g0a.Container{{Name: "relay-1", Image: "sha256:" + relayImage, Argv: []string{"voip-relay", "run", "--demo-media"}}}
	if !reflect.DeepEqual(relays, want) {
		t.Errorf("relays outside %+v, want %+v", relays, want)
	}
	code, _, stderr = run2("m01", "-out", filepath.Join(t.TempDir(), "run"),
		"-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.205", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", relayArgv)
	if want := "relay 10.89.1.205 is the address of Kamailio or a UA"; code != 2 || !strings.Contains(stderr, want) {
		t.Errorf("relay at Kamailio's address: exit %d, stderr %q; want 2 and %q", code, stderr, want)
	}
}

// TestKindTwoRelays: with a second relay, ua-c calls ua-d through it
// beside ua-a's call, and both calls are checked.
func TestKindTwoRelays(t *testing.T) {
	fakeRun(t, nil, func() {})
	var got []string
	runBeside = func(ctx context.Context, rt *containers.Runtime, td g0a.Tcpdump, tp topology.Topology, dir, runID string, c, b g0a.Call, v kamailiocfg.Variant) (g0a.Session, error) {
		for _, r := range tp.Relays {
			got = append(got, fmt.Sprintf("%s %v:%d %d-%d", r.Name, r.IP, r.NGPort, r.MediaMin, r.MediaMax))
		}
		got = append(got, fmt.Sprintf("beside %s %s %q", b.Caller, b.Callee, v.OfferFlags))
		return runM01(ctx, rt, td, tp, dir, runID, c, v)
	}
	var relays []g0a.Container
	record := evidence
	evidence = func(in g0a.EvidenceInput) (runjson.Run, error) {
		relays = in.RelaysOutside
		return record(in)
	}
	analyzeBeside = func(_ string, _ topology.Topology, _, b g0a.Call) []g0a.Check {
		got = append(got, "checked "+b.Caller+" "+b.Callee)
		return nil
	}
	t.Cleanup(func() { runBeside, analyzeBeside = g0a.RunBeside, g0a.AnalyzeBeside })
	code, _, stderr := run2(append(twoRelays(filepath.Join(t.TempDir(), "run"), relayB...), "-offer-flag", "direction=external")...)
	want := []string{"relay-1 10.89.1.3:25002 20256-20511", "relay-2 10.89.1.3:25001 20000-20255", `beside ua-c ua-d ["direction=external"]`, "checked ua-c ua-d"}
	if code != 0 || !slices.Equal(got, want) {
		t.Errorf("exit %d, stderr %q, run %q; want 0 and %q", code, stderr, got, want)
	}
	if len(relays) != 2 || relays[1].Name != "relay-2" || !slices.Equal(relays[1].Argv, []string{"voip-relay", "b"}) {
		t.Errorf("relays outside %+v, want relay-2 with its own argv second", relays)
	}
}

// kubevoip are the arguments of g0run m01 into out through a relay of
// image, a -relay-image value.
func kubevoip(out, image string) []string {
	return []string{"m01", "-out", out, "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24", "-relay", "10.89.1.240",
		"-relay-ng-port", "2223", "-relay-media", "20000-20255", "-relay-image", image, "-relay-argv", `["rtpengine"]`}
}

// otherImage is an image ID that no fake podman prints.
const otherImage = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

// pulledRelay are the flags of a second relay of image, a -relay-image value.
func pulledRelay(image string) []string {
	return []string{"-relay", "10.89.1.241", "-relay-ng-port", "2223", "-relay-media", "20256-20511", "-relay-image", image, "-relay-argv", `["rtpengine"]`}
}

// A relay image given with REF that is one of the run's own is refused
// before the run.
func TestKindRelayImageOwn(t *testing.T) {
	fakeRun(t, nil, func() {})
	fakePodman(t, relayImage)
	ran := false
	runM01 = func(context.Context, *containers.Runtime, g0a.Tcpdump, topology.Topology, string, string, g0a.Call, kamailiocfg.Variant) (g0a.Session, error) {
		ran = true
		return g0a.Session{}, nil
	}
	ref := "ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:" + relayImage
	code, _, stderr := run2(kubevoip(filepath.Join(t.TempDir(), "run"), relayImage+"="+ref)...)
	if want := "is the run's own image"; code != 2 || ran || !strings.Contains(stderr, want) {
		t.Errorf("exit %d, ran %v, stderr %q; want 2, no run and %q", code, ran, stderr, want)
	}
}

// A relay image given with its pinned reference goes to run.json's
// build.images once, however many relays run it.
func TestKindRelayImagePulled(t *testing.T) {
	fakeRun(t, nil, func() {})
	runBeside = func(ctx context.Context, rt *containers.Runtime, td g0a.Tcpdump, tp topology.Topology, dir, runID string, c, _ g0a.Call, v kamailiocfg.Variant) (g0a.Session, error) {
		return runM01(ctx, rt, td, tp, dir, runID, c, v)
	}
	analyzeBeside = func(string, topology.Topology, g0a.Call, g0a.Call) []g0a.Check { return nil }
	t.Cleanup(func() { runBeside, analyzeBeside = g0a.RunBeside, g0a.AnalyzeBeside })
	var images []g0a.Image
	record := evidence
	evidence = func(in g0a.EvidenceInput) (runjson.Run, error) {
		images = in.RelayImages
		return record(in)
	}
	const ref = "ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:24c144dab013d1a1c0b5ed663391a7d4b0042c5383bb833ad52ddd97f1897a8e"
	code, _, stderr := run2(slices.Concat(kubevoip(filepath.Join(t.TempDir(), "run"), relayImage+"="+ref), pulledRelay(relayImage+"="+ref))...)
	want := []g0a.Image{{Name: "kubevoip-rtpengine", Ref: ref, ID: "sha256:" + relayImage}}
	if code != 0 || !reflect.DeepEqual(images, want) {
		t.Errorf("exit %d, stderr %q, relay images %+v; want 0 and %+v", code, stderr, images, want)
	}
}

// Each -offer-flag goes to the offer flags of Kamailio's config.
func TestKindOfferFlag(t *testing.T) {
	fakeRun(t, nil, func() {})
	runM01 = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, tp topology.Topology, dir, runID string, c g0a.Call, v kamailiocfg.Variant) (g0a.Session, error) {
		// As RunM01 lays out dir before it starts anything.
		return g0a.Session{}, errors.Join(g0a.Prepare(dir, runID, tp, c, 0, "podman"), g0a.WriteVariant(dir, v))
	}
	out := filepath.Join(t.TempDir(), "run")
	code, _, stderr := run2(append(kubevoip(out, relayImage), "-offer-flag", "direction=external")...)
	cfg, err := os.ReadFile(filepath.Join(out, "kamailio/g0-variant.cfg"))
	if want := `#!define G0_OFFER_FLAGS "replace-origin direction=external"`; code != 0 || err != nil || !strings.Contains(string(cfg), want) {
		t.Errorf("exit %d, stderr %q, g0-variant.cfg %q, %v; want 0 and %s", code, stderr, cfg, err, want)
	}
	for want, args := range map[string][]string{
		"-offer-flag goes with -network": {"m01", "-out", out, "-offer-flag", "direction=external"},
		`flag "a\"b" is not allowed`:     append(kubevoip(out, relayImage), "-offer-flag", `a"b`),
	} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, want) {
			t.Errorf("%q: exit %d, stderr %q; want 2 and %q", args, code, stderr, want)
		}
	}
}

func TestAnalyzeKind(t *testing.T) {
	k, err := topology.Kind("dravoip-g1-demo", netip.MustParsePrefix("10.89.1.0/24"), netip.MustParseAddrPort("10.89.1.3:25001"), 20000, 20255)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "run")
	if err := g0a.Prepare(out, lab.NewRunID(), k, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}, 0, "podman"); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := run2("analyze", "-out", out)
	if want := "not a run on G0a's network"; code != 2 || stdout != "" || !strings.Contains(stderr, want) {
		t.Errorf("analyze of a kind run: exit %d, stdout %q, stderr %q; want 2, nothing and %q", code, stdout, stderr, want)
	}
}

func TestTcpdumpByRuntime(t *testing.T) {
	for runtime, want := range map[string]string{"podman": "podman", "docker": "sudo"} {
		called := fakePodman(t, "")
		if err := os.WriteFile(filepath.Join(filepath.Dir(called), "docker"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CONTAINER_RUNTIME", runtime)
		var got []string
		runM01 = func(_ context.Context, rt *containers.Runtime, td g0a.Tcpdump, _ topology.Topology, _, _ string, _ g0a.Call, _ kamailiocfg.Variant) (g0a.Session, error) {
			got = append([]string{rt.Name}, td.Command("br-x").Args...)
			return g0a.Session{}, errors.New("stop here")
		}
		t.Cleanup(func() { runM01 = g0a.RunM01 })
		if code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run")); code != 1 || len(got) < 2 || got[0] != runtime || got[1] != want {
			t.Errorf("%s: exit %d, stderr %q, runtime and tcpdump argv %q; want the capture through %s", runtime, code, stderr, got, want)
		}
	}
}

func TestRuntimeBinary(t *testing.T) {
	// Not podman: the runtime CONTAINER_RUNTIME names.
	called := fakePodman(t, "")
	t.Setenv("CONTAINER_RUNTIME", "docker")
	code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run"))
	if code != 1 || !strings.Contains(stderr, `"docker"`) {
		t.Errorf("exit %d, stderr %q; want 1 and no docker", code, stderr)
	}
	if _, err := os.Stat(called); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("podman was called: %v", err)
	}
}

func TestMinAvailable(t *testing.T) {
	called := fakePodman(t, "")
	code, _, stderr := run2("m01", "-out-root", t.TempDir(), "-min-available", "60000")
	if code != 1 || !strings.Contains(stderr, "MemAvailable") || !strings.Contains(stderr, "-min-available") {
		t.Errorf("exit %d, stderr %q; want 1 and the memory floor", code, stderr)
	}
	if _, err := os.Stat(called); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("podman was called: %v", err)
	}
	// The flag overrides the variable; the fake podman then shows
	// leftovers everywhere.
	fakePodman(t, "dravoip-g0a-relay-1")
	t.Setenv("DRAVOIP_MIN_AVAILABLE_GIB", "60000")
	if code, _, stderr := run2("m01", "-out-root", t.TempDir(), "-min-available", "0"); code != 1 || !strings.Contains(stderr, "leftovers") {
		t.Errorf("exit %d, stderr %q; want 1 and the leftovers", code, stderr)
	}
}

func TestOutRoot(t *testing.T) {
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {})
	root := filepath.Join(t.TempDir(), "g0a")
	code, stdout, stderr := run2("m01", "-out-root", root)
	dir, report, _ := strings.Cut(stdout, "\n")
	if code != 0 || filepath.Dir(dir) != root || !strings.HasPrefix(report, "ok run\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0, the run directory under %s, then the report", code, stdout, stderr, root)
	}
	b, err := os.ReadFile(filepath.Join(dir, g0a.RunIDFile))
	if err != nil || strings.TrimSpace(string(b)) != filepath.Base(dir) {
		t.Errorf("%s holds %q, %v; want the run ID that names the directory", g0a.RunIDFile, b, err)
	}
	for _, f := range []string{"smoke.txt", "run.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
}

func TestRefused(t *testing.T) {
	// Every podman call names a leftover container, so the run is refused
	// before it prepares the directory, and nothing is written there.
	fakePodman(t, "dravoip-g0a-relay-1")
	out := t.TempDir()
	code, _, stderr := run2("m01", "-out", out)
	if code != 1 || !strings.Contains(stderr, "podman rm -f dravoip-g0a-relay-1") {
		t.Errorf("exit %d, stderr %q; want 1 and the leftover", code, stderr)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) > 0 {
		t.Errorf("%s holds %v (%v), want it empty", out, entries, err)
	}
}

func TestSignal(t *testing.T) {
	// A podman that lets the run prepare its directory and then hangs on
	// network create, after leaving a mark.
	bin := t.TempDir()
	script := `#!/bin/sh
case "$*" in
"container exists"* | "network exists"*) exit 1 ;;
"image inspect --format {{.Id}}"*) echo 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef ;;
"image inspect --format {{json"*) echo '{}' ;;
"image inspect"*) echo patch ;;
"network create"*) : > "$0.create"; exec sleep 30 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv(g0a.MinAvailableVar, "0")
	out := filepath.Join(t.TempDir(), "run")
	// Buffered, and waited on with the marker: a run that returns before
	// the marker must not leave the test waiting forever.
	done := make(chan int, 1)
	var stderr strings.Builder
	go func() { done <- Run([]string{"m01", "-out", out}, io.Discard, &stderr) }()
	deadline := time.After(20 * time.Second)
	for _, err := os.Stat(filepath.Join(bin, "podman.create")); err != nil; _, err = os.Stat(filepath.Join(bin, "podman.create")) {
		select {
		case code := <-done:
			t.Fatalf("run returned %d before network create; stderr %q", code, stderr.String())
		case <-deadline:
			t.Fatal("no network create within 20s")
		case <-time.After(10 * time.Millisecond):
		}
	}
	// Without a handler, this ends the test binary.
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		// The context kills the hanging podman.
		if code != 1 || !strings.Contains(stderr.String(), "create network") {
			t.Errorf("exit %d, stderr %q; want 1 and the canceled network create", code, stderr.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("run did not return after SIGINT")
	}
	if _, err := os.Stat(filepath.Join(out, "smoke.txt")); err != nil {
		t.Errorf("the canceled run was not analyzed: %v", err)
	}
}

func TestOtherRunsDirectory(t *testing.T) {
	// A podman with nothing left over and every image. While g0run checks
	// the host, another run claims -out and starts its g0run.log there.
	out := filepath.Join(t.TempDir(), "run")
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1 $2" in
"container exists"|"network exists") exit 1 ;;
"image inspect") echo patched ;;
"image exists") mkdir -p "$OUT" && echo r0 > "$OUT/run-id" && echo "run r0" > "$OUT/g0run.log" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv(g0a.MinAvailableVar, "0")
	t.Setenv("OUT", out)
	code, _, stderr := run2("m01", "-out", out)
	if code != 1 || !strings.Contains(stderr, "is not empty") {
		t.Errorf("exit %d, stderr %q; want 1 and the refusal", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(out, "smoke.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("g0run wrote smoke.txt into the other run's directory: %v", err)
	}
}

func TestConmonScan(t *testing.T) {
	// A podman with nothing left over and every image; the network create
	// after the preflight fails.
	bin := t.TempDir()
	script := `#!/bin/sh
case "$*" in
"container exists"* | "network exists"* | "network create"*) exit 1 ;;
"image inspect --format {{.Id}}"*) echo 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef ;;
"image inspect --format {{json"*) echo '{}' ;;
"image inspect"*) echo patched ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv(g0a.MinAvailableVar, "0")
	if code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run")); code != 1 || !strings.Contains(stderr, "create network") {
		t.Errorf("exit %d, stderr %q; want 1 and the failed network create", code, stderr)
	}

	// A conmon under ProcRoot whose container podman does not list.
	proc := t.TempDir()
	if err := os.Mkdir(filepath.Join(proc, "4242"), 0o755); err != nil {
		t.Fatal(err)
	}
	argv := "conmon\x00-c\x00abc\x00-r\x00/usr/bin/crun\x00-n\x00dravoip-g0a-relay-1\x00"
	if err := os.WriteFile(filepath.Join(proc, "4242", "cmdline"), []byte(argv), 0o644); err != nil {
		t.Fatal(err)
	}
	old := g0a.ProcRoot
	g0a.ProcRoot = proc
	t.Cleanup(func() { g0a.ProcRoot = old })
	if code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run")); code != 1 || !strings.Contains(stderr, "conmon pid 4242 of dravoip-g0a-relay-1") {
		t.Errorf("exit %d, stderr %q; want 1 and the orphan conmon", code, stderr)
	}
}

// fakeRun stands in for RunM01, which claims dir for runID and succeeds,
// for Analyze, which calls during and then reports checks, and for
// Evidence, which gives the record of runjson's smoke fixture.
func fakeRun(t *testing.T, checks []g0a.Check, during func()) {
	t.Helper()
	fakeRunErr(t, g0a.Session{}, nil, checks, during)
}

// fakeRunErr is fakeRun with a RunM01 that returns s and err.
func fakeRunErr(t *testing.T, s g0a.Session, err error, checks []g0a.Check, during func()) {
	t.Helper()
	fakePodman(t, "")
	runM01 = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, _ topology.Topology, dir, runID string, _ g0a.Call, _ kamailiocfg.Variant) (g0a.Session, error) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return s, err
		}
		return s, errors.Join(err, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644))
	}
	analyze = func(string, topology.Topology, g0a.Call) []g0a.Check {
		during()
		return checks
	}
	analyzePortBlock = func(string, topology.Topology, g0a.Call) []g0a.Check {
		during()
		return append(slices.Clone(checks), g0a.Check{Name: "port block analysis"})
	}
	// Absolute, for a test that changes the working directory.
	fixture, _ := filepath.Abs("../../runjson/testdata/g0a-smoke.json")
	evidence = func(g0a.EvidenceInput) (runjson.Run, error) {
		f, err := os.Open(fixture)
		if err != nil {
			return runjson.Run{}, err
		}
		defer func() { _ = f.Close() }()
		return runjson.Decode(f)
	}
	blockChecks = func(string, topology.Topology, g0a.Call, []runjson.Injection) []g0a.Check {
		return []g0a.Check{{Name: "inject block"}}
	}
	t.Cleanup(func() {
		runM01, analyze, analyzePortBlock = g0a.RunM01, g0a.Analyze, g0a.AnalyzePortBlock
		blockChecks, evidence = g0a.PortBlockChecks, g0a.Evidence
	})
}

func TestRunFromSession(t *testing.T) {
	ok := []g0a.Check{{Name: "sip bye answered"}}
	for _, tc := range []struct {
		name string
		s    g0a.Session
		err  error
		want string
	}{
		{"image rebuilt", g0a.Session{Problems: []string{"image x: build record has ID 1, the run used 2"}}, nil, "build record has ID 1"},
		{"kamcmd", g0a.Session{Problems: []string{"kamcmd cfg.get tm cancel_b_method at the end: exit status 1"}}, nil, "kamcmd"},
		{"ua failed", g0a.Session{}, errors.New("start dravoip-g0a-ua-a: exit status 125"), "start dravoip-g0a-ua-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRunErr(t, tc.s, tc.err, ok, func() {})
			out := filepath.Join(t.TempDir(), "run")
			code, stdout, _ := run2("m01", "-out", out)
			first, _, _ := strings.Cut(stdout, "\n")
			if code != 1 || !strings.HasPrefix(first, "failed run: ") || !strings.Contains(first, tc.want) {
				t.Errorf("exit %d, first line %q; want 1 and the failed run", code, first)
			}
			smoke, err := os.ReadFile(filepath.Join(out, "smoke.txt"))
			if err != nil || string(smoke) != stdout {
				t.Errorf("smoke.txt = %q, %v; want stdout", smoke, err)
			}
			f, err := os.Open(filepath.Join(out, "run.json"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			r, err := runjson.Decode(f)
			if err != nil || len(r.Smoke) != 2 || r.Smoke[0].Name != "run" || r.Smoke[0].OK || "failed run: "+r.Smoke[0].Error != first ||
				r.Smoke[1] != (runjson.SmokeCheck{Name: "sip bye answered", OK: true}) {
				t.Errorf("run.json smoke %+v, %v", r.Smoke, err)
			}
		})
	}
	// A record that is not valid is not written, and the run fails.
	fakeRun(t, []g0a.Check{{Name: "run"}}, func() {})
	out := filepath.Join(t.TempDir(), "run")
	if code, _, stderr := run2("m01", "-out", out); code != 1 || !strings.Contains(stderr, "listed twice") {
		t.Errorf("exit %d, stderr %q; want 1 and the Validate error", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(out, "run.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("run.json: %v", err)
	}
}

func TestSignalDuringAnalysis(t *testing.T) {
	ok := []g0a.Check{{Name: "sip bye answered"}}
	fakeRun(t, ok, func() {})
	if code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run")); code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0 with every check ok", code, stderr)
	}
	// A Ctrl-C while the checks run: they finish, but the exit is not 0.
	fakeRun(t, ok, func() {
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Error(err)
		}
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // for the signal to arrive
	})
	if code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run")); code != 1 || !strings.Contains(stderr, "interrupted") {
		t.Errorf("exit %d, stderr %q; want 1 and interrupted", code, stderr)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestStdoutWriteFails(t *testing.T) {
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {})
	var stderr strings.Builder
	if code := Run([]string{"m01", "-out", filepath.Join(t.TempDir(), "run")}, brokenWriter{}, &stderr); code != 1 || !strings.Contains(stderr.String(), "broken pipe") {
		t.Errorf("exit %d, stderr %q; want 1 and the write error", code, stderr.String())
	}
}

func TestMissingEvidence(t *testing.T) {
	// The run went well, but its record has no capture point: the run
	// check fails and says so, and run.json is still valid.
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {})
	fixture := evidence
	evidence = func(in g0a.EvidenceInput) (runjson.Run, error) {
		r, err := fixture(in)
		r.Captures = nil
		return r, err
	}
	out := filepath.Join(t.TempDir(), "run")
	code, stdout, stderr := run2("m01", "-out", out)
	first, _, _ := strings.Cut(stdout, "\n")
	if code != 1 || !strings.HasPrefix(first, "failed run: ") || !strings.Contains(first, "no capture record") {
		t.Errorf("exit %d, first line %q, stderr %q; want 1 and the missing capture record", code, first, stderr)
	}
	f, err := os.Open(filepath.Join(out, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if r, err := runjson.Decode(f); err != nil || r.Smoke[0].OK {
		t.Errorf("run.json: %v, run check %+v", err, r.Smoke)
	}
}

func TestRunJSONWriteFails(t *testing.T) {
	// An I/O error while the record is written: smoke.txt and the rest of
	// the run directory stay, and the failure is reported.
	out := filepath.Join(t.TempDir(), "run")
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {
		if err := os.Mkdir(filepath.Join(out, "run.json"), 0o755); err != nil {
			t.Error(err)
		}
	})
	code, stdout, stderr := run2("m01", "-out", out)
	if code != 1 || !strings.Contains(stderr, "run.json") {
		t.Errorf("exit %d, stderr %q; want 1 and the run.json error", code, stderr)
	}
	if b, err := os.ReadFile(filepath.Join(out, "smoke.txt")); err != nil || string(b) != stdout || !strings.HasPrefix(stdout, "ok run\n") {
		t.Errorf("smoke.txt = %q, %v; want the report %q", b, err, stdout)
	}
	for name, want := range map[string]bool{g0a.RunIDFile: true, "run.json.tmp": false} {
		if _, err := os.Stat(filepath.Join(out, name)); (err == nil) != want {
			t.Errorf("%s: %v, want it there: %v", name, err, want)
		}
	}
}

// orderWriter records whether smoke.txt was there when the report was
// written to it.
type orderWriter struct {
	smoke string
	there bool
}

func (w *orderWriter) Write(p []byte) (int, error) {
	_, err := os.Stat(w.smoke)
	w.there = err == nil
	return len(p), nil
}

func TestSmokeBeforeStdout(t *testing.T) {
	// A closed pipe kills g0run on the write to stdout, so smoke.txt goes
	// first.
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {})
	out := filepath.Join(t.TempDir(), "run")
	w := &orderWriter{smoke: filepath.Join(out, "smoke.txt")}
	if code := Run([]string{"m01", "-out", out}, w, io.Discard); code != 0 || !w.there {
		t.Errorf("exit %d; smoke.txt there at the stdout write: %v", code, w.there)
	}
}

func TestMemoryFloor(t *testing.T) {
	// More than any host has: g0run refuses before podman is called.
	called := fakePodman(t, "")
	t.Setenv("DRAVOIP_MIN_AVAILABLE_GIB", "60000")
	out := filepath.Join(t.TempDir(), "run")
	code, _, stderr := run2("m01", "-out", out)
	if code != 1 || !strings.Contains(stderr, "MemAvailable") || !strings.Contains(stderr, "DRAVOIP_MIN_AVAILABLE_GIB") {
		t.Errorf("exit %d, stderr %q; want 1 and the memory floor", code, stderr)
	}
	if _, err := os.Stat(called); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("podman was called: %v", err)
	}
}

func TestAnalyzeOffline(t *testing.T) {
	// A run that got as far as Prepare, then failed: the real Analyze runs.
	fakeRunErr(t, g0a.Session{}, errors.New("start dravoip-g0a-relay-1: exit status 125"), nil, nil)
	runM01 = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, _ topology.Topology, dir, runID string, c g0a.Call, _ kamailiocfg.Variant) (g0a.Session, error) {
		if err := g0a.Prepare(dir, runID, topology.G0a(), c, 0, "podman"); err != nil {
			return g0a.Session{}, err
		}
		return g0a.Session{}, errors.New("start dravoip-g0a-relay-1: exit status 125")
	}
	analyze = g0a.Analyze
	out := filepath.Join(t.TempDir(), "run")
	if code, _, stderr := run2("m01", "-out", out, "-duration", "7s"); code != 1 {
		t.Fatalf("m01 exit %d, stderr %q", code, stderr)
	}
	smoke, err := os.ReadFile(filepath.Join(out, "smoke.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, want, _ := strings.Cut(string(smoke), "\n")
	code, first, stderr := run2("analyze", "-out", out)
	_, second, _ := run2("analyze", "-out", out)
	if code != 1 || first != want || second != first {
		t.Errorf("analyze exit %d, stderr %q, stdout\n%s\nthen\n%s\nwant smoke.txt without its run line\n%s", code, stderr, first, second, want)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "smoke.txt")); !bytes.Equal(b, smoke) {
		t.Error("analyze changed smoke.txt")
	}

	// A recording deleted: its check fails and says which file.
	if err := os.WriteFile(filepath.Join(out, "ua-b/out/rec.wav"), []byte("RIFF"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(out, "ua-b/out/rec.wav")); err != nil {
		t.Fatal(err)
	}
	_, report, _ := run2("analyze", "-out", out)
	if !strings.Contains(report, "failed ua-b recording: ") || !strings.Contains(report, "ua-b/out/rec.wav") {
		t.Errorf("report\n%s\nlacks the missing recording", report)
	}

	if err := os.Remove(filepath.Join(out, g0a.CallFile)); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := run2("analyze", "-out", out); code != 1 || !strings.Contains(stderr, g0a.CallFile) {
		t.Errorf("analyze without %s: exit %d, stderr %q", g0a.CallFile, code, stderr)
	}
	for _, args := range [][]string{{"analyze"}, {"analyze", "-out", out, "extra"}, {"analyze", "-dir", out}} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage:") {
			t.Errorf("g0run %q: exit %d, stderr %q", args, code, stderr)
		}
	}
}
