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

package labctl

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestUpNetworks(t *testing.T) {
	h := newFakeHost(t)
	e, _, err := upWith(t, h, UpOptions{VMUser: "dravoip"}, upPhase{"networks", networks})
	if err != nil {
		t.Fatal(err)
	}
	xml := filepath.Join(e.StateDir, "builds", testBuild, "xml")
	var got []string
	for _, c := range h.calls {
		if k := strings.TrimPrefix(strings.Join(c, " "), virshKey()); strings.HasPrefix(k, "net-define") || strings.HasPrefix(k, "net-start") {
			got = append(got, k)
		}
	}
	want := []string{"net-define " + xml + "/dravoip-lab-mgmt.xml", "net-start dravoip-lab-mgmt",
		"net-define " + xml + "/dravoip-lab-media.xml", "net-start dravoip-lab-media"}
	if !slices.Equal(got, want) {
		t.Errorf("virsh %q", got)
	}
	s := load(t, e.StateDir)
	for _, n := range []struct{ name, uuid, bridge string }{{lab.MgmtNetwork, mgmtUUID, lab.MgmtBridge}, {lab.MediaNetwork, mediaUUID, lab.MediaBridge}} {
		r, ok := recordOf(s.Current, KindNetwork, n.name)
		if !ok || r.Step != StepCreated || r.Detail["uuid"] != n.uuid || r.Detail["bridge"] != n.bridge {
			t.Errorf("%s recorded %+v", n.name, r)
		}
		if h.networks[n.name].build != testBuild {
			t.Errorf("%s marked %q", n.name, h.networks[n.name].build)
		}
	}
	var rec struct {
		Networks   []lab.NetRecord
		Forwarding []lab.ForwardRead
	}
	if err := readJSONLoose(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), &rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Networks) != 2 || rec.Networks[0].UUID != mgmtUUID || len(rec.Forwarding) != 2 || rec.Forwarding[1].Value != 1 {
		t.Errorf("record %+v", rec)
	}
	if b, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "host", lab.LibvirtRulesFile)); err != nil ||
		string(b) != "ip saddr 10.78.0.0/24 ip daddr != 10.78.0.0/24 masquerade\n" {
		t.Errorf("%s: %q, %v; want the lab's masquerade rule", lab.LibvirtRulesFile, b, err)
	}
	for _, c := range h.calls {
		if k := strings.Join(c, " "); strings.Contains(k, "sysctl") || strings.Contains(k, "ip_forward") {
			t.Errorf("argv %q", k)
		}
	}
	// Classify takes the networks as this build's.
	f, err := Discover(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := Classify(context.Background(), e, f, s); err != nil || len(v.Foreign)+len(v.Unknown) != 0 || len(v.Owned) != 2 {
		t.Errorf("classify %+v %v", v, err)
	}
}

func TestUpNetworksNoMgmtRule(t *testing.T) {
	// An empty rules file would let every G0b run match a lab whose
	// lab-mgmt rules are all gone.
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	exec := newTools(h).exec
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		out, stderr, err := exec(ctx, argv, stdin)
		return []byte(strings.Replace(string(out), mgmtNAT, "", 1)), stderr, err
	}
	forUp(t, upPhase{"networks", networks})
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil || !strings.Contains(err.Error(), "no rule for lab-mgmt") {
		t.Errorf("up: %v, want no rule for lab-mgmt", err)
	}
	if _, err := os.Stat(filepath.Join(e.StateDir, "builds", testBuild, "host", lab.LibvirtRulesFile)); err == nil {
		t.Errorf("%s written without a lab-mgmt rule", lab.LibvirtRulesFile)
	}
}

func TestUpNetworksNFCall(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	tl.nfCall = map[string]int{lab.MediaBridge: 1}
	e.Exec = tl.exec
	forUp(t, upPhase{"networks", networks})
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil || !strings.Contains(err.Error(), "bridge lab-media passes frames to netfilter") {
		t.Errorf("up: %v", err)
	}
}

func TestUpNetworksForwarding(t *testing.T) {
	h := newFakeHost(t)
	root, _ := newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	h.before[virshKey("net-start", lab.MgmtNetwork)] = func() { setFile(root, "proc/sys/net/ipv4/ip_forward", "0\n") }
	forUp(t, upPhase{"networks", networks})
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil || !strings.Contains(err.Error(), "ip_forward is 0 after net-start") {
		t.Errorf("up: %v", err)
	}
}

func TestUpTable(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	e.Exec = tl.exec
	intent := false
	h.before[sudoKey("nft", "-f", "-")] = func() {
		b, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "resources.json"))
		intent = err == nil && strings.Contains(string(b), `"name": "bridge dravoip_lab",`+"\n      \"step\": \"intent\"")
	}
	forUp(t, upPhase{"table", table})
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr
	want := lab.LabTable(lab.TableConfig{ProbeTap: "lm-ua-1", UATaps: []lab.Tap{
		{Name: "lm-ua-1", IPs: []netip.Addr{ip("10.77.0.21"), ip("10.77.0.23")}},
		{Name: "lm-ua-2", IPs: []netip.Addr{ip("10.77.0.22"), ip("10.77.0.24")}},
	}})
	saved, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "table.nft"))
	if err != nil || string(saved) != want || tl.stdin != want || !intent {
		t.Errorf("table.nft %q, stdin %q, intent first %t: %v", saved, tl.stdin, intent, err)
	}
	for _, c := range h.calls {
		if slices.Contains(c, "nft") && slices.Contains(c, "-f") && !slices.Equal(c, []string{"sudo", "-n", "--", "nft", "-f", "-"}) {
			t.Errorf("nft -f with a path: %q", c)
		}
	}
	r, ok := recordOf(load(t, e.StateDir).Current, KindTable, tableName)
	if !ok || r.Step != StepCreated || r.Detail["sha256"] != sha256Hex(labListing) {
		t.Errorf("table recorded %+v", r)
	}
	f, err := Discover(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := Classify(context.Background(), e, f, load(t, e.StateDir)); err != nil || len(v.Owned) != 1 || len(v.Foreign) != 0 {
		t.Errorf("classify %+v %v", v, err)
	}
}

func TestUpTableListedOtherwise(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	h.out[sudoKey("nft", "-s", "list", "table", "bridge", "dravoip_lab")] = "table bridge dravoip_lab {\n}\n"
	forUp(t, upPhase{"table", table})
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil || !strings.Contains(err.Error(), "lists as no lab table") {
		t.Errorf("up: %v", err)
	}
	if r, _ := recordOf(load(t, e.StateDir).Pending, KindTable, tableName); r.Step != StepIntent {
		t.Errorf("table recorded %+v", r)
	}
}

// TestUpInjector starts on a host without /run/netns, which up makes.
func TestUpInjector(t *testing.T) {
	h := newFakeHost(t)
	e, _, err := upWith(t, h, UpOptions{VMUser: "dravoip"}, upPhase{"injector", injector})
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, c := range lab.G0b().InjectorUp() {
		want = append(want, sudoKey(c...))
	}
	var got []string
	for _, c := range h.calls {
		if k := strings.Join(c, " "); strings.HasPrefix(k, "sudo -n -- ip ") || strings.HasPrefix(k, "sudo -n -- install ") {
			got = append(got, k)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("commands %q, want %q", got, want)
	}
	f, err := Discover(t.Context(), e)
	if err != nil || !f.Injector {
		t.Fatalf("Discover: injection point %t, %v", f.Injector, err)
	}
	v, err := Classify(t.Context(), e, f, load(t, e.StateDir))
	if err != nil || !slices.ContainsFunc(v.Owned, func(r Resource) bool { return r.Kind == KindInjector && r.Step == StepCreated }) {
		t.Errorf("Classify: owned %+v, foreign %q: %v", v.Owned, v.Foreign, err)
	}
}
