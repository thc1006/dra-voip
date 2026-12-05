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
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// Analyze runs the smoke checks on the run directory of call c. A missing
// file fails the checks that need it; nothing seen in an unreadable capture
// passes.
func Analyze(dir string, t topology.Topology, c Call) []Check {
	udps, st, readErr := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	checks := captureChecks(dir, st, readErr)
	for _, ua := range []string{c.Caller, c.Callee} {
		for _, ch := range CheckUA(filepath.Join(dir, ua, "out")) {
			ch.Name = ua + " " + ch.Name
			checks = append(checks, ch)
		}
	}
	// Each recording must hold the tone Prepare gave the peer.
	checks = append(checks,
		toneCheck(dir, c.Caller, tone.Frequencies[1], tone.Frequencies[0]),
		toneCheck(dir, c.Callee, tone.Frequencies[0], tone.Frequencies[1]))

	legs, sip := CheckSIP(udps, t, c)
	klog, logErr := os.ReadFile(filepath.Join(dir, "logs", containerName(t, "kamailio")+".log"))
	ng := CheckNG(udps, t, c, klog)
	seen := slices.Concat(sip, CheckRTP(udps, st, t, c, legs), ng)
	for i := range seen {
		switch {
		case seen[i].Name == kamailioLogCheck:
			if logErr != nil {
				seen[i].Err = logErr
			}
		case readErr != nil:
			seen[i].Err = fmt.Errorf("capture not read: %w", readErr)
		}
	}
	return append(checks, seen...)
}

func captureChecks(dir string, st capture.Stats, readErr error) []Check {
	stderr, err := os.ReadFile(filepath.Join(dir, "capture/tcpdump.stderr"))
	listening, drops := Check{Name: "capture listening", Err: err}, Check{Name: "capture drops", Err: err}
	if err == nil && !bytes.Contains(stderr, []byte("listening on ")) {
		listening.Err = errors.New(`tcpdump.stderr has no "listening on"`)
	}
	// Not required to be 0: the smoke uses only the packets it saw.
	if m := kernelDrops.FindSubmatch(stderr); m != nil {
		drops.Detail = string(m[0])
	} else if err == nil {
		drops.Err = errors.New("tcpdump printed no kernel drop count")
	}

	code, err := os.ReadFile(filepath.Join(dir, "capture/tcpdump.exit"))
	if s := strings.TrimSpace(string(code)); err == nil && s != "0" {
		err = fmt.Errorf("tcpdump exited with %s", s)
	}
	stopped := Check{Name: "capture stopped", Err: err}

	read := Check{Name: "capture read", Err: readErr, Detail: fmt.Sprintf("%d UDP datagrams in %d frames", st.UDP, st.Frames)}
	if readErr == nil && st.IncompleteTail {
		read.Err = errors.New("bridge.pcap ends inside a record")
	} else if readErr == nil && st.Truncated > 0 {
		read.Err = fmt.Errorf("%d frames cut short", st.Truncated)
	}
	frags := Check{Name: "capture fragments", Err: readErr,
		Detail: fmt.Sprintf("%d fragments, %d reassembled, %d dropped", st.Fragments, st.Reassembled, st.FragmentsDropped)}
	if readErr == nil && st.FragmentsDropped > 0 {
		frags.Err = fmt.Errorf("%d fragments not put together", st.FragmentsDropped)
	}
	return []Check{listening, stopped, drops, read, frags}
}

// toneCheck checks ua's recording for want and against other.
func toneCheck(dir, ua string, want, other float64) Check {
	_, s, err := wav.Read(filepath.Join(dir, ua, "out/rec.wav"))
	if err == nil {
		err = CheckTone(s, want, other)
	}
	return Check{Name: ua + " tone", Err: err}
}

// WriteReport writes one line per check, "ok <name>" or "failed <name>:
// <reason>", with the detail in parentheses. A smoke run gives no verdict,
// so the report never says PASS.
func WriteReport(w io.Writer, checks []Check) error {
	var b strings.Builder
	for _, c := range checks {
		if c.Err == nil {
			fmt.Fprintf(&b, "ok %s", c.Name)
		} else {
			fmt.Fprintf(&b, "failed %s: %s", c.Name, strings.ReplaceAll(strings.TrimSpace(c.Err.Error()), "\n", "; "))
		}
		if c.Detail != "" {
			fmt.Fprintf(&b, " (%s)", c.Detail)
		}
		b.WriteString("\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}
