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
	"fmt"
	"io/fs"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// GateNames are the gates of this version, in the order a run takes them.
var GateNames = []string{
	"lab-build", "needs-revert", "lab-snapshot-state", "clean-start", "monitor-ready",
	"bridge-netfilter", "lab-table", "lab-table-counter", "libvirt-tables", "libvirt-rules", "mgmt-route",
	"ip-forward", "kernel-taint", "kernel-release", "libvirt-version", "host-memory",
	"boot-files", "clocksource", lab.ConvergenceGate, "epsilon-rel", "probe-coverage", "image-id",
}

// MinMemAvailableKiB is the MemAvailable a run needs on the lab host.
const MinMemAvailableKiB = 4 << 20

// category is the reason category of gate.
func category(gate string) string {
	switch gate {
	case lab.ConvergenceGate, "epsilon-rel":
		return "declared-limit"
	case "monitor-ready", "probe-coverage":
		return "observation-requirement"
	}
	return "precondition"
}

// reason is why gate keeps a run from starting, as <category>/<gate>: why.
func reason(gate, format string, a ...any) string {
	return category(gate) + "/" + gate + ": " + fmt.Sprintf(format, a...)
}

// gateOf is the gate a reason names.
func gateOf(r string) string {
	_, rest, _ := strings.Cut(r, "/")
	g, _, _ := strings.Cut(rest, ":")
	return g
}

// Outcomes is every gate of GateNames: run if it is in ran, ok if no
// reason names it.
func Outcomes(ran, reasons []string) []lab.GateOutcome {
	var out []lab.GateOutcome
	for _, g := range GateNames {
		o := lab.GateOutcome{Name: g, Ran: slices.Contains(ran, g)}
		var why []string
		for _, r := range reasons {
			if gateOf(r) == g {
				why = append(why, r)
			}
		}
		o.OK, o.Reason = o.Ran && len(why) == 0, strings.Join(why, "; ")
		if !o.Ran {
			o.Reason = ""
		}
		out = append(out, o)
	}
	return out
}

// HostFacts are the lab host readings a run's gates take.
type HostFacts struct {
	Kernel                                lab.KernelState
	Bridge                                bridgenf.State
	Clocksource, Libvirt, QEMU            string
	IPv4Forward                           int
	MemAvailableKiB                       int64
	ProbeCounterBefore, ProbeCounterAfter uint64
	LibvirtRulesSHA256                    string
	Routes                                []RouteCheck
}

// RouteCheck is the route to one lab VM's management address.
type RouteCheck struct {
	Addr      netip.Addr `json:"addr"`
	OK        bool       `json:"ok"`
	RawSHA256 string     `json:"rawSHA256"`
}

// probeFrame sends one broadcast frame of EtherType 0x88b5 from media0
// with its own source address and prints the bytes sent; the lab table
// counts it.
const probeFrame = `import socket
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
s.bind(("media0", 0))
print(s.send(b"\xff" * 6 + s.getsockname()[4] + b"\x88\xb5" + bytes(46)))`

// hostInt reads one integer file of the lab host.
func hostInt(name string) (int64, error) {
	b, err := fs.ReadFile(hostRoot, name)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

// hostGates reads the lab host and returns its facts, the gates it took
// and why they keep the run from starting. A read that fails is a reason
// of its gate, never a pass.
func hostGates(ctx context.Context, d Deps) (h HostFacts, ran, why []string) {
	take := func(gate string, err error, detail string) {
		ran = append(ran, gate)
		if err != nil {
			why = append(why, reason(gate, "%v", err))
		} else if detail != "" {
			why = append(why, reason(gate, "%s", detail))
		}
	}
	var err error
	h.Bridge, err = readBridge(ctx, d)
	_, bad := h.Bridge.LabOK([]string{lab.MgmtBridge, lab.MediaBridge})
	take("bridge-netfilter", err, strings.Join(bad, "; "))
	tables, terr := d.sudo(ctx, "nft", "list", "tables")
	has := func(t string) bool { return hasLine(tables, t) }
	labTable := terr == nil && has("table bridge dravoip_lab")
	take("lab-table", terr, when(!labTable, "table bridge dravoip_lab is missing"))
	if labTable {
		h.ProbeCounterBefore, h.ProbeCounterAfter, err = probeCounter(ctx, d)
		take("lab-table-counter", err, when(h.ProbeCounterAfter != h.ProbeCounterBefore+1,
			"the probe counter went from %d to %d, want one more", h.ProbeCounterBefore, h.ProbeCounterAfter))
	}
	take("libvirt-tables", terr, when(!has("table ip libvirt_network"), "table ip libvirt_network is missing"))
	fwd, err := hostInt("proc/sys/net/ipv4/ip_forward")
	h.IPv4Forward = int(fwd)
	switch {
	case err != nil:
	case len(d.Build.Forwarding) == 0:
		err = fmt.Errorf("the build record has no ip_forward read")
	case fwd != 1 || h.IPv4Forward != d.Build.Forwarding[0].Value:
		err = fmt.Errorf("ip_forward is %d, the build read %d; want 1", fwd, d.Build.Forwarding[0].Value)
	}
	take("ip-forward", err, "")
	base, ok := d.buildHost()
	h.Kernel, err = lab.ReadKernelState(hostRoot)
	if err == nil && !ok {
		err = fmt.Errorf("the build record has no host state")
	}
	ran = append(ran, "kernel-taint", "kernel-release")
	if err != nil {
		why = append(why, reason("kernel-release", "%s: %v", lab.HostRole, err))
	} else {
		why = append(why, labeled(lab.HostRole, lab.CheckKernel(h.Kernel, 0, base.Kernel.Release))...)
	}
	h.Clocksource, _ = clock.Clocksource(hostRoot) // recorded only: the host's is not kvm-clock
	out, err := d.host(ctx, "env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "version")
	h.Libvirt, h.QEMU = versionOf(out, "Using library: libvirt "), versionOf(out, "Running hypervisor: QEMU ")
	take("libvirt-version", err, when(h.Libvirt != base.Libvirt || h.QEMU != base.QEMU || h.Libvirt == "",
		"libvirt %q and QEMU %q, the build had %q and %q", h.Libvirt, h.QEMU, base.Libvirt, base.QEMU))
	h.MemAvailableKiB, err = memAvailable()
	take("host-memory", err, when(h.MemAvailableKiB < MinMemAvailableKiB, "MemAvailable %d KiB, under %d",
		h.MemAvailableKiB, MinMemAvailableKiB))
	return h, ran, why
}

// when is the detail of a reason if c holds, otherwise none.
func when(c bool, format string, a ...any) string {
	if c {
		return fmt.Sprintf(format, a...)
	}
	return ""
}

// labeled puts the machine after the item of each reason.
func labeled(machine string, why []string) []string {
	for i, r := range why {
		head, tail, _ := strings.Cut(r, ": ")
		why[i] = head + ": " + machine + ": " + tail
	}
	return why
}

// versionOf returns what follows prefix on a line of out.
func versionOf(out []byte, prefix string) string {
	for l := range strings.Lines(string(out)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), prefix); ok {
			return v
		}
	}
	return ""
}

func memAvailable() (int64, error) {
	b, err := fs.ReadFile(hostRoot, "proc/meminfo")
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "MemAvailable:" && f[2] == "kB" {
			return strconv.ParseInt(f[1], 10, 64)
		}
	}
	if err == nil {
		err = fmt.Errorf("/proc/meminfo has no MemAvailable in kB")
	}
	return 0, err
}

// readBridge reads the bridge netfilter state of the lab host.
func readBridge(ctx context.Context, d Deps) (bridgenf.State, error) {
	var s bridgenf.State
	lsmod, err := d.host(ctx, "lsmod")
	if err != nil {
		return s, err
	}
	s.BrNetfilterLoaded, s.NFConntrackBridgeLoaded = bridgenf.ParseLsmod(string(lsmod))
	if s.Global, err = bridgenf.ReadGlobal(func(name string) ([]byte, error) {
		return fs.ReadFile(hostRoot, "proc/sys/net/bridge/"+name)
	}); err != nil {
		return s, err
	}
	s.Bridges = map[string]bridgenf.Flags{}
	for _, br := range []string{lab.MgmtBridge, lab.MediaBridge} {
		out, err := d.host(ctx, "ip", "-d", "-j", "link", "show", br)
		if err != nil {
			return s, err
		}
		name, f, err := bridgenf.ParseLink(out)
		if err != nil {
			return s, err
		}
		s.Bridges[name] = f
	}
	ruleset, err := d.sudo(ctx, "nft", "-j", "list", "ruleset")
	if err == nil {
		s.BridgeCtRules, err = bridgenf.BridgeCtRules(ruleset)
	}
	return s, err
}

// probeCounter reads the lab table's probe counter before and after ua-1
// sends one probe frame.
func probeCounter(ctx context.Context, d Deps) (before, after uint64, err error) {
	read := func() (uint64, error) {
		out, err := d.sudo(ctx, "nft", "-j", "list", "table", "bridge", "dravoip_lab")
		if err != nil {
			return 0, err
		}
		return lab.ProbeCounter(out)
	}
	if before, err = read(); err != nil {
		return 0, 0, err
	}
	sent, err := d.vm(ctx, "ua-1", "sudo", "-n", "python3", "-I", "-c", probeFrame)
	if err == nil && strings.TrimSpace(string(sent)) != "60" {
		err = fmt.Errorf("ua-1 sent %q bytes of the probe frame, want 60", sent)
	}
	if err != nil {
		return before, 0, err
	}
	after, err = read()
	return before, after, err
}
