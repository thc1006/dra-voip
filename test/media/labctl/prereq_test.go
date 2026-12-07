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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
)

var testNow = time.Date(2026, 12, 7, 8, 42, 1, 0, time.UTC)

// upEnv is h's Env with a fixed clock and sleeps that only advance it.
func upEnv(h *fakeHost) Env {
	e := h.env()
	now := testNow
	e.Now = func() time.Time { return now }
	e.Sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	return e
}

func TestReadHostState(t *testing.T) {
	h := newFakeHost(t)
	_, mounts := newHostReads(t, h)
	e := upEnv(h)
	mounts[e.StateDir] = fakeMount{dev: 2, avail: 30 * gib, inodes: 900}
	s, raw, err := ReadHostState(context.Background(), e, "before:prereq")
	if err != nil {
		t.Fatal(err)
	}
	if s.Phase != "before:prereq" || !s.At.Equal(testNow) || s.Libvirt != "11.3.0" || s.QEMU != "10.0.13" ||
		s.IPv4Forward != 1 || s.MemAvailableKiB != 41943040 || s.Kernel.Release != "6.12.88+deb13-amd64" ||
		strings.Join(s.AptHolds, ",") != "kubeadm,kubectl,kubelet" || s.TableCount != 3 {
		t.Errorf("host state %+v", s)
	}
	if !s.Bridge.BrNetfilterLoaded || s.Bridge.Global == nil || *s.Bridge.Global != (bridgenf.Flags{}) || s.Bridge.BridgeCtRules {
		t.Errorf("bridge state %+v", s.Bridge)
	}
	if len(s.Free) != 2 || strings.Join(s.Free[0].Roles, ",") != "image,evidence" || s.Free[1].AvailKiB != 30*gib || s.Free[1].InodesFree != 900 {
		t.Errorf("free space %+v", s.Free)
	}
	for _, sum := range []string{s.TablesSHA256, s.RulesetSHA256, s.IPRuleSHA256, s.Table52SHA256} {
		if len(sum) != 64 {
			t.Errorf("hash %q", sum)
		}
	}
	if s.Table52SHA256 != sha256Hex(string(raw.Table52)) || len(raw.Ruleset) == 0 || len(raw.IPRule) == 0 {
		t.Errorf("raw %+v", raw)
	}
	var etc etcBaseline
	if err := json.Unmarshal(raw.EtcBaseline, &etc); err != nil || etc.AppArmor["TEMPLATE.qemu"] == "" || etc.Qemu["networks/default.xml"] == "" {
		t.Errorf("etc baseline %s: %v", raw.EtcBaseline, err)
	}
	if _, raw, _ := ReadHostState(context.Background(), e, "after:disks"); raw.EtcBaseline != nil {
		t.Errorf("after:disks lists /etc: %s", raw.EtcBaseline)
	}
	if left, err := os.ReadDir(e.StateDir); err != nil || len(left) != 0 {
		t.Errorf("state directory holds %v, %v", left, err)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q", c)
	}
}

func TestReadHostStateKeepsTableNamesOut(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	h.tables = append(h.tables, "table inet someone_else")
	e := upEnv(h)
	s, raw, err := ReadHostState(context.Background(), e, "before:prereq")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "someone_else") || s.TableCount != 4 || s.TablesSHA256 != sha256Hex(string(raw.Tables)) {
		t.Errorf("host state %s", b)
	}
	a, err := NewAttempt(e.StateDir, "lab-20261207T084201Z-e324", raw)
	if err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadFile(filepath.Join(a.dir(), "host", "tables-before-prereq.txt"))
	if err != nil || !strings.Contains(string(list), "table inet someone_else\n") {
		t.Errorf("table list %q: %v", list, err)
	}
}

func TestReadHostStateLabBridges(t *testing.T) {
	h := newFakeHost(t)
	root, _ := newHostReads(t, h)
	setFile(root, "sys/class/net/lab-mgmt/type", "1\n")
	h.out["ip -d -j link show lab-mgmt"] = `[{"ifname":"lab-mgmt","linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":1,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`
	h.out[sudoKey("nft", "-j", "list", "ruleset")] = bridgeCtJSON
	s, _, err := ReadHostState(context.Background(), upEnv(h), "after:networks")
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := s.Bridge.Bridges["lab-mgmt"]; !ok || f.IPTables != 1 || len(s.Bridge.Bridges) != 1 || !s.Bridge.BridgeCtRules {
		t.Errorf("bridge state %+v", s.Bridge)
	}
}

func TestReadHostStateFails(t *testing.T) {
	for name, change := range map[string]func(*fakeHost){
		"virsh version":     func(h *fakeHost) { h.out[virshKey("version")] = "Using library: libvirt 11.3.0\n" },
		"ip rule fails":     func(h *fakeHost) { delete(h.out, "ip rule"); h.fail["ip rule"] = errExit },
		"tables unreadable": func(h *fakeHost) { h.tables = []string{"tables: none"} },
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			newHostReads(t, h)
			change(h)
			if _, _, err := ReadHostState(context.Background(), upEnv(h), "before:prereq"); err == nil {
				t.Error("no error")
			}
		})
	}
}
