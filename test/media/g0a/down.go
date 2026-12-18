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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// NewRunID returns the UTC time and four random hex digits.
func NewRunID() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b) // never fails
	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b)
}

// stopper is the capture as down sees it.
type stopper interface{ Stop() (StopResult, error) }

// session records what a run created, so down removes that and nothing else.
type session struct {
	rt         *containers.Runtime
	runID, dir string
	now        func() time.Time
	sleep      func(time.Duration)
	callEnd    time.Time // the capture time of the 200 for the BYE, if any
	networks   []string  // each added once this run tried to create it
	containers []string  // in start order, failed starts and kamailio -c included
	capture    stopper
	natCapture stopper                     // inside the NAT, if the run has one
	promisc    func(context.Context) error // stops the promisc readings
	natPromisc func(context.Context) error // those of the bridge inside the NAT
	logErr     error                       // the first failure to write g0run.log
	rec        Session                     // what the run did
	// mask leaves the run's paths out of what it writes; see hostPaths.
	mask *strings.Replacer
}

// logf appends a timestamped line to g0run.log.
func (s *session) logf(format string, args ...any) {
	f, err := os.OpenFile(filepath.Join(s.dir, "g0run.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err == nil {
		_, err = fmt.Fprintf(f, "%s %s\n", s.now().UTC().Format(time.RFC3339Nano), s.masked(fmt.Sprintf(format, args...)))
		err = errors.Join(err, f.Close())
	}
	if err != nil && s.logErr == nil {
		s.logErr = err
	}
}

// snmpFiles hold /proc/net/snmp of the bridge's network namespace, read
// right before the capture starts and right after it stops.
var snmpFiles = [2]string{"capture/snmp-before.txt", "capture/snmp-after.txt"}

func (s *session) recordSNMP(ctx context.Context, file string) error {
	b, err := s.rt.NetnsSNMP(ctx)
	if err == nil {
		err = os.WriteFile(filepath.Join(s.dir, file), b, 0o644)
	}
	return err
}

// storageOnly reports container name if only storage knows it, as after
// a creation cut short; its label cannot be read, so down leaves it.
func (s *session) storageOnly(ctx context.Context, name string) error {
	ok, err := s.rt.ExistsInStorage(ctx, name)
	if err == nil && ok {
		err = fmt.Errorf("%s exists in storage only, maybe this run's; check it, then remove it with: %s", name, s.rt.CommandLine("rm", "-f", name))
	}
	return err
}

// foreign fails unless label is this run's; the error says how to remove the
// resource by hand.
func (s *session) foreign(name, label, cmd string) error {
	if label == s.runID {
		return nil
	}
	return fmt.Errorf("not removing %s of run %q; remove it with: %s", name, label, cmd)
}

// down stops the capture first, since the bridge goes away with the last
// container, then stops each container, saves its log and removes it, then
// the networks. It goes on past errors and returns them all.
func down(ctx context.Context, s *session) error {
	var errs []error
	fail := func(err error) {
		if err != nil {
			s.logf("down: %v", err)
			errs = append(errs, err)
		}
	}
	if s.capture != nil {
		// Packets that reach tcpdump just before SIGINT can be lost; the last
		// of the call should be well in. A zero callEnd is long past.
		if d := s.callEnd.Add(time.Second).Sub(s.now()); d > 0 {
			s.logf("waiting %v after the BYE response before stopping the capture", d)
			s.sleep(d)
		}
		if s.promisc != nil {
			if err := s.promisc(ctx); err != nil {
				fail(fmt.Errorf("write %s: %w", promiscFile, err))
			}
		}
		at := s.now()
		res, err := s.capture.Stop()
		c := &s.rec.Setup.Capture
		c.End, c.Stop = s.now(), res
		if res.Signaled {
			c.SignalAt = at
		}
		fail(err)
		if s.natCapture != nil {
			fail(s.stopNATCapture(ctx))
		}
		// Stop returns stderr, which starts with the pid line, only once
		// tcpdump has ended.
		if res.Stderr != "" {
			fail(os.WriteFile(filepath.Join(s.dir, "capture/tcpdump.stderr"), []byte(s.masked(res.Stderr)), 0o644))
			fail(os.WriteFile(filepath.Join(s.dir, "capture/tcpdump.exit"), []byte(strconv.Itoa(res.ExitCode)+"\n"), 0o644))
			drops := "unknown"
			if res.DropsKnown {
				drops = strconv.Itoa(res.KernelDrops)
			}
			s.logf("capture stopped: exit %d, kernel drops %s", res.ExitCode, drops)
		}
		if err := s.recordLinkStats(ctx, s.rec.Setup.Bridge, LinkStatsFiles[1]); err != nil {
			fail(fmt.Errorf("record %s: %w", LinkStatsFiles[1], err))
		}
		if err := s.recordSNMP(ctx, snmpFiles[1]); err != nil {
			fail(fmt.Errorf("record %s: %w", snmpFiles[1], err))
		} else {
			s.logf("record %s: ok", snmpFiles[1])
		}
		if err := s.recordHostState(ctx, HostStateFiles[1]); err != nil {
			fail(fmt.Errorf("record %s: %w", HostStateFiles[1], err))
		} else {
			s.logf("record %s: ok", HostStateFiles[1])
		}
	}
	for _, n := range slices.Backward(s.containers) {
		if ok, err := s.rt.Exists(ctx, n); err != nil || !ok {
			fail(err)
			if err == nil {
				fail(s.storageOnly(ctx, n))
			}
			continue
		}
		label, err := s.rt.Label(ctx, n, runLabel)
		if err == nil {
			err = s.foreign(n, label, s.rt.CommandLine("rm", "-f", n))
		}
		if err != nil {
			fail(err)
			continue
		}
		// The log is read after the stop, so it has what the process wrote
		// while it shut down, and also when the stop failed.
		fail(s.rt.Stop(ctx, n, 10*time.Second))
		out, err := s.rt.Logs(ctx, n)
		fail(err)
		fail(os.WriteFile(filepath.Join(s.dir, "logs", n+".log"), []byte(s.masked(string(out))), 0o644))
		if err := s.rt.Remove(ctx, n); err != nil {
			fail(err)
			continue
		}
		fail(conmonGone(ctx, s.rt, n))
	}
	for _, n := range slices.Backward(s.networks) {
		// A create that failed may have left it, or found someone else's.
		ok, err := s.rt.NetworkExists(ctx, n)
		if err == nil && ok {
			var label string
			if label, err = s.rt.NetworkLabel(ctx, n, runLabel); err == nil {
				err = s.foreign(n, label, s.rt.CommandLine("network", "rm", n))
			}
			if err == nil {
				err = s.rt.NetworkRemove(ctx, n)
			}
		}
		fail(err)
	}
	cs, ns, err := s.rt.Owned(ctx, runLabel+"="+s.runID)
	fail(err)
	if left := slices.Concat(cs, ns); len(left) > 0 {
		fail(fmt.Errorf("run %s left %q behind", s.runID, left))
	}
	return errors.Join(errs...)
}

// conmonGone waits up to conmonWait, within ctx, for the conmon of removed
// container n to exit, and reports one that has not.
func conmonGone(ctx context.Context, rt *containers.Runtime, n string) error {
	ctx, cancel := context.WithTimeout(ctx, conmonWait)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		left := orphanConmons(rt, []string{n})
		if len(left) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%v still runs after podman rm; end it with: %s", left[0], left[0].cleanup())
		case <-tick.C:
		}
	}
}
