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
	"testing"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// cleanHost is a fake host with the images present and nothing of ours left.
func cleanHost(t *testing.T) *fake {
	return newFake(t).
		on("ps -a --filter label=io.dravoip.tool=g0run", fixed("", nil)).
		on("network ls --filter label=io.dravoip.tool=g0run", fixed("", nil)).
		on("network exists", fixed("", exit(1))).
		on("container exists", fixed("", exit(1))).
		on("ps --filter name=^dravoip-", fixed("", nil)).
		on("image exists", fixed("", nil)).
		on("image inspect --format {{index .Config.Labels \"dra-voip.upstream.patch\"}} "+PjsuaImage, fixed("wav_writer.c: flush\n", nil)).
		on("image inspect --format {{index .Config.Labels \"dra-voip.upstream.jb-patch\"}} "+PjsuaImage, fixed("pjsua_app_config.c: --jb-init\n", nil))
}

func noRemovals(t *testing.T, f *fake) {
	t.Helper()
	for _, c := range f.calls() {
		for _, bad := range []string{"rm ", "network rm", "run ", "network create"} {
			if strings.HasPrefix(c, bad) {
				t.Errorf("CheckClean called podman %s", c)
			}
		}
	}
}

func checkClean(t *testing.T, f *fake) error {
	return CheckClean(t.Context(), f.runtime(), topology.G0a(), m01, runContainers, false)
}

func wantErr(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one containing %q", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error does not contain %q:\n%v", p, err)
		}
	}
}

func TestCleanHost(t *testing.T) {
	f := cleanHost(t)
	if err := checkClean(t, f); err != nil {
		t.Fatal(err)
	}
	// Every fixed name is checked, labeled or not.
	for _, n := range []string{"kamailio", "kamailio-check", "relay-1", "relay-2", "ua-a", "ua-b"} {
		if !slices.Contains(f.calls(), "container exists dravoip-g0a-"+n) {
			t.Errorf("dravoip-g0a-%s not checked", n)
		}
	}
	if !slices.Contains(f.calls(), "network exists dravoip-g0a") {
		t.Error("network dravoip-g0a not checked")
	}
}

func TestRefuseLeftovers(t *testing.T) {
	f := cleanHost(t).
		on("ps -a --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a-relay-1\n", nil)).
		on("network ls --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a\n", nil))
	wantErr(t, checkClean(t, f), "dravoip-g0a-relay-1", "podman rm -f dravoip-g0a-relay-1", "podman network rm dravoip-g0a")
	noRemovals(t, f)
}

func TestRefuseForeignName(t *testing.T) {
	f := cleanHost(t).on("network exists dravoip-g0a", fixed("", nil))
	wantErr(t, checkClean(t, f), "dravoip-g0a", "podman network rm dravoip-g0a")
	noRemovals(t, f)
}

func TestMissingImage(t *testing.T) {
	t.Run("rtpengine", func(t *testing.T) {
		f := cleanHost(t).on("image exists "+RTPengineImage, fixed("", exit(1)))
		wantErr(t, checkClean(t, f), "hack/build-images.sh rtpengine")
	})
	t.Run("pjsua without patch", func(t *testing.T) {
		f := cleanHost(t).on("image inspect", fixed("\n", nil))
		wantErr(t, checkClean(t, f), PjsuaImage, "flush patch", "hack/build-images.sh pjsua")
	})
	t.Run("pjsua without jitter buffer patch", func(t *testing.T) {
		f := cleanHost(t).on("image inspect --format {{index .Config.Labels \"dra-voip.upstream.jb-patch\"}}", fixed("\n", nil))
		wantErr(t, checkClean(t, f), PjsuaImage, "jitter buffer patch", "hack/build-images.sh pjsua")
	})
	t.Run("kamailio", func(t *testing.T) {
		f := cleanHost(t).on("image exists "+kamailiocfg.Image, fixed("", exit(1)))
		wantErr(t, checkClean(t, f), "podman pull "+kamailiocfg.Image)
	})
	t.Run("nft-helper", func(t *testing.T) {
		f := cleanHost(t).on("image exists "+NftHelperImage, fixed("", exit(1)))
		if err := checkClean(t, f); err != nil {
			t.Errorf("a run without nft: %v", err)
		}
		wantErr(t, CheckClean(t.Context(), f.runtime(), topology.G0a(), m01, runContainers+1, true), "hack/build-images.sh nft-helper")
	})
}

func TestTooManyContainers(t *testing.T) {
	four := "dravoip-b2-w\ndravoip-b2-x\ndravoip-spike-y\ndravoip-spike-z\n"
	f := cleanHost(t).on("ps --filter name=^dravoip-", fixed(four, nil))
	wantErr(t, checkClean(t, f), "dravoip-b2-w", "dravoip-b2-x", "dravoip-spike-y", "dravoip-spike-z")
	noRemovals(t, f)

	f = cleanHost(t).on("ps --filter name=^dravoip-", fixed("dravoip-b2-w\ndravoip-b2-x\ndravoip-spike-y\n", nil))
	if err := checkClean(t, f); err != nil {
		t.Errorf("3 running: %v", err)
	}
}

func TestCheckCleanStorageOnly(t *testing.T) {
	// A container whose creation was cut short: only storage knows it.
	f := cleanHost(t).on("container exists --external dravoip-g0a-relay-1", fixed("", nil))
	wantErr(t, checkClean(t, f), "dravoip-g0a-relay-1", "podman rm -f dravoip-g0a-relay-1")
	noRemovals(t, f)
}

func TestMinAvailable(t *testing.T) {
	for v, want := range map[string]int64{"": 4 << 30, "64": 64 << 30, "0": 0} {
		if got, err := minAvailable(v); err != nil || got != want {
			t.Errorf("minAvailable(%q) = %d, %v; want %d", v, got, err, want)
		}
	}
	for _, v := range []string{"x", "-1", "4.5"} {
		if _, err := minAvailable(v); err == nil {
			t.Errorf("minAvailable(%q) passed", v)
		}
	}
}

func TestCheckMemory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "meminfo")
	meminfo = file
	t.Cleanup(func() { meminfo = "/proc/meminfo" })
	write := func(kb string) {
		if err := os.WriteFile(file, []byte("MemTotal: 67108864 kB\nMemAvailable: "+kb+" kB\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(MinAvailableVar, "")
	write("5242880") // 5 GiB
	if err := CheckMemory(); err != nil {
		t.Errorf("5 GiB with the default floor: %v", err)
	}
	write("4194304") // 4 GiB, not over it
	wantErr(t, CheckMemory(), "MemAvailable is 4 GiB, want over 4", MinAvailableVar)
	t.Setenv(MinAvailableVar, "64")
	write("67108864")
	wantErr(t, CheckMemory(), "want over 64")
}

func TestCheckMemoryNoMemAvailable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "meminfo")
	meminfo = file
	t.Cleanup(func() { meminfo = "/proc/meminfo" })
	if err := os.WriteFile(file, []byte("MemTotal: 67108864 kB\nMemFree: 5242880 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(MinAvailableVar, "")
	wantErr(t, CheckMemory(), "no MemAvailable")
}

func TestPreflightNFTHelper(t *testing.T) {
	// A leftover nft-helper is refused like any of the run's names.
	f := cleanHost(t).on("container exists dravoip-g0a-nft-helper", fixed("", nil))
	wantErr(t, checkClean(t, f), "podman rm -f dravoip-g0a-nft-helper")
	// With 3 others running, M01 fits and the port block's sixth does not.
	three := "dravoip-b2-w\ndravoip-b2-x\ndravoip-spike-y\n"
	f = cleanHost(t).on("ps --filter name=^dravoip-", fixed(three, nil))
	if err := CheckClean(t.Context(), f.runtime(), topology.G0a(), m01, runContainers+1, true); err == nil {
		t.Error("6 more over 3 running: no error")
	}
}

func TestCheckCleanRelaysOutside(t *testing.T) {
	k := outsideTopology(t)
	// The kind nodes are dravoip- containers too.
	nodes := "dravoip-g1-demo-control-plane\ndravoip-g1-demo-worker\ndravoip-other-1\ndravoip-other-2\n"
	f := cleanHost(t).
		on("network exists dravoip-g0a", fixed("", nil)).
		on("ps --filter name=^dravoip-", fixed(nodes, nil))
	if err := CheckClean(t.Context(), f.runtime(), k, m01, 3, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls() {
		if strings.Contains(c, "relay-") {
			t.Errorf("checked %s for relays that run outside", c)
		}
	}
	noRemovals(t, f)
	f = cleanHost(t).on("ps --filter name=^dravoip-", fixed(nodes+"dravoip-other-3\ndravoip-other-4\n", nil))
	wantErr(t, CheckClean(t.Context(), f.runtime(), k, m01, 3, false),
		"network dravoip-g0a, where the relays run, does not exist", "this run adds 3, over the limit of 8")
}
