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

package g0b

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestHostGatesPass(t *testing.T) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	h, ran, why := hostGates(context.Background(), builtDeps(t, f))
	if len(why) > 0 {
		t.Fatalf("a healthy host: %q", why)
	}
	want := []string{"bridge-netfilter", "lab-table", "lab-table-counter", "lab-table-clean", "libvirt-tables", "ip-forward",
		"thp-defrag", "kernel-taint", "kernel-release", "libvirt-version", "host-memory"}
	if !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if h.ProbeCounterAfter != h.ProbeCounterBefore+1 || h.Libvirt != "11.3.0" || h.QEMU != "10.0.13" ||
		h.MemAvailableKiB != 40000000 || h.IPv4Forward != 1 || h.Clocksource != "tsc" || !h.BareMetal {
		t.Errorf("facts %+v", h)
	}
}

func TestHostGatesDrift(t *testing.T) {
	for _, tc := range []struct {
		want   string
		files  map[string]string
		answer func(where string, argv []string) (string, error, bool)
	}{
		{want: "precondition/bridge-netfilter: bridge-nf-call-iptables is 1",
			files: map[string]string{"proc/sys/net/bridge/bridge-nf-call-iptables": "1",
				"proc/sys/net/bridge/bridge-nf-call-ip6tables": "0", "proc/sys/net/bridge/bridge-nf-call-arptables": "0"},
			answer: answerTo("lsmod", "Module Size Used by\nbr_netfilter 1 0\n")},
		{want: "precondition/lab-table: table bridge dravoip_lab is missing",
			answer: answerTo("sudo -n -- nft list tables", "table ip libvirt_network\ntable ip6 libvirt_network\n")},
		{want: "precondition/lab-table-counter: the probe counter went from 0 to 0",
			answer: answerTo("sudo -n python3 -I -c", "60\n")},
		{want: "precondition/lab-table-clean: table bridge dravoip_lab lists with SHA-256",
			answer: answerTo("sudo -n -- nft -s list table bridge dravoip_lab", "table bridge dravoip_lab {\n\tchain pre {\n\t\tip daddr 10.77.0.11 drop comment \"dravoip:block\"\n\t}\n}\n")},
		{want: "precondition/libvirt-tables: table ip libvirt_network is missing",
			answer: answerTo("sudo -n -- nft list tables", "table bridge dravoip_lab\ntable ip6 libvirt_network\n")},
		{want: "precondition/libvirt-tables: table ip libvirt_network is missing",
			answer: answerTo("sudo -n -- nft list tables", "table bridge dravoip_lab\n")},
		{want: "precondition/kernel-taint: lab-host: tainted is 512", files: map[string]string{"proc/sys/kernel/tainted": "512"}},
		{want: "precondition/kernel-release: lab-host: release is 6.13", files: map[string]string{"proc/sys/kernel/osrelease": "6.13"}},
		{want: `precondition/libvirt-version: libvirt "11.4.0"`,
			answer: answerTo("virsh -c qemu:///system version", "Using library: libvirt 11.4.0\nRunning hypervisor: QEMU 10.0.13\n")},
		{want: "precondition/host-memory: MemAvailable 4194303 KiB", files: map[string]string{"proc/meminfo": "MemAvailable: 4194303 kB"}},
		{want: "precondition/ip-forward: ip_forward is 0", files: map[string]string{"proc/sys/net/ipv4/ip_forward": "0"}},
		{want: "precondition/thp-defrag: /sys/kernel/mm/transparent_hugepage/defrag is \"always defer defer+madvise [madvise] never\"",
			files: map[string]string{"sys/kernel/mm/transparent_hugepage/defrag": "always defer defer+madvise [madvise] never"}},
		{want: "precondition/lab-table-counter: ", answer: func(where string, argv []string) (string, error, bool) {
			return "", errors.New("ssh: lost"), where == "ua-1"
		}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			files := hostFiles()
			for k, v := range tc.files {
				files[k] = &fstest.MapFile{Data: []byte(v + "\n")}
			}
			useHost(t, files)
			f := newLabFake(t)
			f.answer = tc.answer
			_, _, why := hostGates(context.Background(), builtDeps(t, f))
			if len(why) != 1 || !strings.HasPrefix(why[0], tc.want) {
				t.Errorf("reasons %q, want one starting %q", why, tc.want)
			}
		})
	}
}

// answerTo answers out to each command that contains cmd.
func answerTo(cmd, out string) func(string, []string) (string, error, bool) {
	return func(_ string, argv []string) (string, error, bool) {
		return out, nil, strings.Contains(strings.Join(argv, " "), cmd)
	}
}

func TestOutcomes(t *testing.T) {
	out := Outcomes([]string{"lab-build", "needs-revert"}, []string{"precondition/needs-revert: run x", "precondition/needs-revert: y"})
	if len(out) != len(lab.GateNames) {
		t.Fatalf("%d outcomes, want %d", len(out), len(lab.GateNames))
	}
	g := lab.GatesRecord{Schema: lab.GatesSchema, RunID: "r", Names: lab.GateNames, Gates: out}
	if err := g.Validate("", "r", lab.GateNames, nil); err != nil {
		t.Fatal(err)
	}
	if out[0] != (lab.GateOutcome{Name: "lab-build", Ran: true, OK: true}) ||
		out[1] != (lab.GateOutcome{Name: "needs-revert", Ran: true, Reason: "precondition/needs-revert: run x; precondition/needs-revert: y"}) ||
		out[2] != (lab.GateOutcome{Name: "lab-snapshot-state"}) {
		t.Errorf("outcomes %+v", out[:3])
	}
}

func TestHostGatesNoVersions(t *testing.T) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	f.answer = answerTo("virsh -c qemu:///system version", "")
	d := builtDeps(t, f)
	d.Build.HostStates[0].Libvirt, d.Build.HostStates[0].QEMU = "", ""
	if _, _, why := hostGates(context.Background(), d); len(why) != 1 || !strings.HasPrefix(why[0], "precondition/libvirt-version: ") {
		t.Errorf("no versions on either side: %q", why)
	}
}
