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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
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
// unicast it forwards between ports only in promiscuous mode.
func HostTcpdump(stateDir string) g0a.Tcpdump {
	return g0a.Tcpdump{Ready: g0a.ReadyListening, Command: func(iface string) *exec.Cmd {
		c, err := lab.Sudo(lab.SudoCall{Argv: []string{"tcpdump", "-i", iface, "--immediate-mode", "-s", "0", "-U", "-w", "-"}}, stateDir)
		if err != nil {
			cmd := exec.Command("sudo")
			cmd.Err = err // Start fails with it
			return cmd
		}
		return exec.Command(c.Argv[0], c.Argv[1:]...)
	}}
}

// captureFiles are the pcap, stderr and exit files of iface's capture under
// dir/capture. The bridge's keep the G0a names, which g0a.Analyze reads.
func captureFiles(dir, iface string) (pcap, stderr, exit string) {
	if iface == lab.MediaBridge {
		d := filepath.Join(dir, "capture")
		return filepath.Join(d, "bridge.pcap"), filepath.Join(d, "tcpdump.stderr"), filepath.Join(d, "tcpdump.exit")
	}
	base := filepath.Join(dir, "capture", "tap-"+iface)
	return base + ".pcap", base + ".stderr", base + ".exit"
}

// tapID is the ID of the capture of VM vm's tap.
func tapID(vm string) string { return "tap-" + lab.MediaTap(vm) }

// Captures are the host captures of one run. bridge is the media
// bridge's start, stop and command line, for run.json.
type Captures struct {
	dir    string
	host   func(context.Context, ...string) ([]byte, error)
	ifaces []string
	caps   []*g0a.Capture
	bridge g0a.CaptureRecord
}

// bridgeRecord is where a run keeps the media bridge capture's record.
const bridgeRecord = "capture/bridge.json"

// StartCaptures starts a capture on each of CaptureIfaces(l) into
// dir/capture, each listening before the next starts, then records the
// media bridge's link statistics, read with host. When a capture fails to
// start, it stops those already started before it returns the error.
func StartCaptures(ctx context.Context, td g0a.Tcpdump, host func(context.Context, ...string) ([]byte, error), l lab.Lab, dir string) (*Captures, error) {
	cs := &Captures{dir: dir, host: host}
	for _, iface := range CaptureIfaces(l) {
		pcap, stderr, _ := captureFiles(dir, iface)
		c, err := td.StartFiles(ctx, iface, pcap, stderr)
		if err != nil {
			_, serr := cs.Stop(ctx)
			return nil, errors.Join(fmt.Errorf("capture on %s: %w", iface, err), serr)
		}
		cs.ifaces, cs.caps = append(cs.ifaces, iface), append(cs.caps, c)
		if iface == lab.MediaBridge {
			cs.bridge.Start, cs.bridge.Argv = time.Now().UTC(), td.Command(iface).Args
		}
	}
	if err := cs.recordLinkStats(ctx, g0a.LinkStatsFiles[0]); err != nil {
		_, serr := cs.Stop(ctx)
		return nil, errors.Join(err, serr)
	}
	return cs, nil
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

// Stop stops every capture, records the media bridge's link statistics and
// returns each result by interface. Each capture that exited gets its exit
// code, in decimal and a newline, in its exit file; a G0b run has no G0a
// down to write the bridge's.
func (cs *Captures) Stop(ctx context.Context) (map[string]g0a.StopResult, error) {
	res := map[string]g0a.StopResult{}
	var errs []error
	for i, c := range cs.caps {
		iface := cs.ifaces[i]
		at := time.Now().UTC()
		r, err := c.Stop()
		if iface == lab.MediaBridge {
			cs.bridge.End, cs.bridge.Stop = time.Now().UTC(), r
			if r.Signaled {
				cs.bridge.SignalAt = at
			}
			errs = append(errs, lab.WriteRecord(filepath.Join(cs.dir, bridgeRecord), cs.bridge))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("capture on %s: %w", iface, err))
		}
		select {
		case <-c.Done():
			res[iface] = r
			_, _, exit := captureFiles(cs.dir, iface)
			if err := os.WriteFile(exit, []byte(strconv.Itoa(r.ExitCode)+"\n"), 0o644); err != nil {
				errs = append(errs, err)
			}
		default: // still running: no exit code to write
		}
	}
	if err := cs.recordLinkStats(ctx, g0a.LinkStatsFiles[1]); err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

// BridgeDone is closed when the bridge capture, which g0a.Analyze and the
// call's end read, has exited.
func (cs *Captures) BridgeDone() <-chan struct{} { return cs.caps[0].Done() }
