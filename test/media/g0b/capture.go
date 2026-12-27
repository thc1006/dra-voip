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
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// CaptureIfaces are the lab host interfaces a run captures: the media
// bridge, which g0a.Analyze reads, then each VM's media tap.
func CaptureIfaces(l lab.Lab) []string {
	ifs := []string{lab.MediaBridge}
	for _, vm := range l.Names() {
		ifs = append(ifs, lab.MediaTap(vm))
	}
	return ifs
}

// HostTcpdump captures on the lab host as sudo -n -- tcpdump, from the root
// allowlist. The capture holds that sudo process and stops it with SIGINT,
// which sudo passes on to tcpdump. No -p: a bridge hands the host the
// unicast it forwards between ports only in promiscuous mode. -B is in KiB.
func HostTcpdump(stateDir string) g0a.Tcpdump {
	return g0a.Tcpdump{Ready: g0a.ReadyListening, Command: func(iface string) *exec.Cmd {
		c, err := lab.Sudo(lab.SudoCall{Argv: []string{"tcpdump", "-i", iface, "--immediate-mode", "-B", "16384", "-s", "0", "-U", "-w", "-"}}, stateDir)
		if err != nil {
			cmd := exec.Command("sudo")
			cmd.Err = err // Start fails with it
			return cmd
		}
		return exec.Command(c.Argv[0], c.Argv[1:]...)
	}}
}

// relayTcpdump is the capture of iface on a relay's VM with filter: lo,
// where the gate reaches its relay's NG backend, or any. The background reader
// keeps the ssh session's stdin as fd 3, since sh gives an asynchronous
// list /dev/null, and sends tcpdump SIGINT when it ends; it holds neither
// stdout nor stderr, so the session ends with tcpdump. On any, tcpdump's
// default buffer of 2 MiB has room for only eight packets, so -B, in KiB,
// makes it 16 MiB.
func relayTcpdump(iface string, filter ...string) []string {
	return append([]string{"sudo", "-n", "--", "sh", "-c",
		`exec 3<&0; (cat <&3 >/dev/null; kill -INT $$) >/dev/null 2>&1 & i=$1; shift; exec tcpdump -i "$i" --immediate-mode -B 16384 -s 0 -U -w - "$@"`,
		"sh", iface}, filter...)
}

// vmTcpdump captures on a lab VM over ssh as relayTcpdump does.
func vmTcpdump(s lab.SSH, host netip.Addr, filter ...string) g0a.Tcpdump {
	return g0a.Tcpdump{Ready: g0a.ReadyStdin, Command: func(iface string) *exec.Cmd {
		argv, err := s.Argv(host, relayTcpdump(iface, filter...))
		if err != nil {
			cmd := exec.Command("ssh")
			cmd.Err = err // Start fails with it
			return cmd
		}
		return exec.Command(argv[0], argv[1:]...)
	}}
}

// captureFiles are the pcap, stderr, exit and record files of iface's
// capture under dir/capture. The bridge's keep the G0a names, which
// g0a.Analyze reads.
func captureFiles(dir, iface string) (pcap, stderr, exit, record string) {
	if iface == lab.MediaBridge {
		d := filepath.Join(dir, "capture")
		return filepath.Join(d, "bridge.pcap"), filepath.Join(d, "tcpdump.stderr"), filepath.Join(d, "tcpdump.exit"), filepath.Join(d, "bridge.json")
	}
	base := filepath.Join(dir, "capture", "tap-"+iface)
	return base + ".pcap", base + ".stderr", base + ".exit", base + ".json"
}

// relayFiles are those of the capture on relay VM vm.
func relayFiles(dir, vm string) (pcap, stderr, exit, record string) {
	base := filepath.Join(dir, "capture", relayID(vm))
	return base + ".pcap", base + ".stderr", base + ".exit", base + ".json"
}

// relayFilterFile is the filter validation of the capture on relay VM vm.
func relayFilterFile(dir, vm string) string {
	return filepath.Join(dir, "capture", relayID(vm)+"-filter.txt")
}

// tapID is the ID of the capture of VM vm's tap.
func tapID(vm string) string { return "tap-" + lab.MediaTap(vm) }

// relayID is the ID of the capture on relay VM vm.
func relayID(vm string) string { return "relay-" + vm }

// Captures are the captures of one run, on the lab host and on the G2
// path on the relays' VMs, with each one's start, stop and command line,
// for run.json.
type Captures struct {
	dir     string
	host    func(context.Context, ...string) ([]byte, error)
	names   []string    // each capture's interface or relay VM
	files   [][2]string // and its exit and record files
	caps    []*g0a.Capture
	records []g0a.CaptureRecord
}

// StartCaptures starts a capture on each of CaptureIfaces(l) into
// dir/capture, each listening before the next starts, then records the
// media bridge's link statistics, read with host. When a capture fails to
// start, it stops those already started before it returns the error.
func StartCaptures(ctx context.Context, td g0a.Tcpdump, host func(context.Context, ...string) ([]byte, error), l lab.Lab, dir string) (*Captures, error) {
	cs := &Captures{dir: dir, host: host}
	for _, iface := range CaptureIfaces(l) {
		pcap, stderr, exit, record := captureFiles(dir, iface)
		c, err := td.StartFiles(ctx, iface, pcap, stderr)
		if err != nil {
			_, serr := cs.Stop(ctx)
			return nil, errors.Join(fmt.Errorf("capture on %s: %w", iface, err), serr)
		}
		cs.add(iface, exit, record, c, g0a.CaptureRecord{Start: time.Now().UTC(), Argv: td.Command(iface).Args})
	}
	if err := cs.recordLinkStats(ctx, g0a.LinkStatsFiles[0]); err != nil {
		_, serr := cs.Stop(ctx)
		return nil, errors.Join(err, serr)
	}
	return cs, nil
}

func (cs *Captures) add(name, exit, record string, c *g0a.Capture, rec g0a.CaptureRecord) {
	cs.names, cs.files = append(cs.names, name), append(cs.files, [2]string{exit, record})
	cs.caps, cs.records = append(cs.caps, c), append(cs.records, rec)
}

// StartRelayCaptures starts a capture on the VM of each of relays into
// dir/capture, as a run on the G2 path does with media false and X04 and
// M12 with media true. Stop ends them.
func StartRelayCaptures(ctx context.Context, d Deps, dir string, relays []topology.Relay, media bool) (*Captures, error) {
	cs := &Captures{dir: dir}
	if err := cs.startRelays(ctx, d, relays, media); err != nil {
		return nil, err
	}
	return cs, nil
}

// startRelays starts a capture of each VM of relays, as startRelay does,
// each listening before the next starts. When one fails, it stops every
// capture of cs.
func (cs *Captures) startRelays(ctx context.Context, d Deps, relays []topology.Relay, media bool) error {
	vms, err := relayVMs(d.Lab, topology.Topology{Relays: relays})
	for _, vm := range vms {
		var rs []topology.Relay
		for _, r := range relays {
			if v, _ := d.Lab.HostOf(r.Name); v.Name == vm {
				rs = append(rs, r)
			}
		}
		if err = cs.startRelay(ctx, d, vm, rs, media); err != nil {
			err = fmt.Errorf("capture on %s: %w", vm, err)
			break
		}
	}
	if err != nil {
		_, serr := cs.Stop(ctx)
		return errors.Join(err, serr)
	}
	return nil
}

// startRelay starts the capture on relay VM vm of relayFilter(rs, media),
// rs being its relays, on lo, or on any with media, once the VM's tcpdump
// has shown that the filter keeps their packets and only theirs, and
// records the versions of its tcpdump and libpcap.
func (cs *Captures) startRelay(ctx context.Context, d Deps, vm string, rs []topology.Relay, media bool) error {
	v, err := d.Lab.VM(vm)
	if err != nil {
		return err
	}
	filter, iface := relayFilter(rs, media), "lo"
	if media {
		iface = "any"
	}
	rec := g0a.CaptureRecord{Argv: relayTcpdump(iface, filter), Filter: filter, Interface: iface}
	if rec.Tcpdump, rec.Libpcap, err = vmTcpdumpVersion(ctx, d, vm); err != nil {
		return err
	}
	if err := checkFilter(ctx, d, v, rs, media, relayFilterFile(cs.dir, vm)); err != nil {
		return err
	}
	pcap, stderr, exit, record := relayFiles(cs.dir, vm)
	c, err := vmTcpdump(d.SSH, v.Mgmt, filter).StartFiles(ctx, iface, pcap, stderr)
	if err != nil {
		return err
	}
	rec.Start = time.Now().UTC()
	cs.add(vm, exit, record, c, rec)
	return nil
}

// natFiles are the files of the capture inside the lab's NAT.
func natFiles(dir string) (pcap, stderr, exit, record string) {
	base := filepath.Join(dir, "capture", g0a.NATInsideID)
	return base + ".pcap", base + ".stderr", base + ".exit", base + ".json"
}

// startNAT starts the capture inside the NAT, on the veth of ua-a's
// namespace on its VM, which carries ua-a's traffic alone and so takes no
// filter. When it fails, it stops every capture of cs.
func (cs *Captures) startNAT(ctx context.Context, d Deps) error {
	rec := g0a.CaptureRecord{Argv: relayTcpdump(lab.UANatVeth), Interface: lab.UANatVeth}
	pcap, stderr, exit, record := natFiles(cs.dir)
	var c *g0a.Capture
	v, err := d.Lab.HostOf("ua-a")
	if err == nil {
		rec.Tcpdump, rec.Libpcap, err = vmTcpdumpVersion(ctx, d, v.Name)
	}
	if err == nil {
		c, err = vmTcpdump(d.SSH, v.Mgmt).StartFiles(ctx, lab.UANatVeth, pcap, stderr)
	}
	if err != nil {
		_, serr := cs.Stop(ctx)
		return errors.Join(fmt.Errorf("capture inside the NAT: %w", err), serr)
	}
	rec.Start = time.Now().UTC()
	cs.add(g0a.NATInsideID, exit, record, c, rec)
	return nil
}

// vmTcpdumpVersion returns the versions of tcpdump and libpcap on vm.
func vmTcpdumpVersion(ctx context.Context, d Deps, vm string) (tcpdump, libpcap string, err error) {
	out, err := d.vm(ctx, vm, "tcpdump", "--version")
	if err != nil {
		return "", "", err
	}
	return g0a.ParseTcpdumpVersion(out)
}

// recordLinkStats saves the media bridge's link statistics to file, or
// the error when the read failed.
func (cs *Captures) recordLinkStats(ctx context.Context, file string) error {
	out, readErr := cs.host(ctx, "ip", "-s", "-j", "link", "show", lab.MediaBridge)
	if err := g0a.WriteLinkStats(filepath.Join(cs.dir, file), lab.MediaBridge, out, readErr); err != nil {
		return fmt.Errorf("record %s: %w", file, err)
	}
	return nil
}

// Stop stops every capture, records the media bridge's link statistics
// unless cs holds relay captures alone, and returns each result by
// interface. Each capture gets its record file and, if it exited, its exit
// code, in decimal and a newline, in its exit file; a G0b run has no G0a
// down to write the bridge's.
func (cs *Captures) Stop(ctx context.Context) (map[string]g0a.StopResult, error) {
	res := map[string]g0a.StopResult{}
	var errs []error
	for i, c := range cs.caps {
		name, rec := cs.names[i], &cs.records[i]
		at := time.Now().UTC()
		r, err := c.Stop()
		// Read before End, so it is never after it.
		last := c.LastWrite()
		rec.End, rec.Stop = time.Now().UTC(), r
		if r.Signaled {
			rec.SignalAt = at
		}
		if rec.Interface != "" {
			rec.LastWriteAt = last.UTC()
		}
		exit, record := cs.files[i][0], cs.files[i][1]
		errs = append(errs, lab.WriteRecord(record, *rec))
		if err != nil {
			errs = append(errs, fmt.Errorf("capture on %s: %w", name, err))
		}
		select {
		case <-c.Done():
			res[name] = r
			if err := os.WriteFile(exit, []byte(strconv.Itoa(r.ExitCode)+"\n"), 0o644); err != nil {
				errs = append(errs, err)
			}
		default: // still running: no exit code to write
		}
	}
	// Relay captures alone have no bridge to read.
	if cs.host == nil {
		return res, errors.Join(errs...)
	}
	if err := cs.recordLinkStats(ctx, g0a.LinkStatsFiles[1]); err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

// BridgeDone is closed when the bridge capture, which g0a.Analyze and the
// call's end read, has exited.
func (cs *Captures) BridgeDone() <-chan struct{} { return cs.caps[0].Done() }
