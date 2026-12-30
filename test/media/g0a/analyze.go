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
	"time"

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
	return append(captureChecks(dir, st, readErr), callChecks(dir, t, c, udps, st, readErr)...)
}

// AnalyzeBeside is Analyze of call c with Analyze's checks of call b,
// which ran beside it; b's checks that do not name one of its UAs get
// "<caller>'s call" first. Each UA's recording is also checked for
// neither tone of the other call.
func AnalyzeBeside(dir string, t topology.Topology, c, b Call) []Check {
	udps, st, readErr := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	checks := append(captureChecks(dir, st, readErr), callChecks(dir, t, c, udps, st, readErr)...)
	for _, ch := range callChecks(dir, t, b, udps, st, readErr) {
		if !strings.HasPrefix(ch.Name, b.Caller+" ") && !strings.HasPrefix(ch.Name, b.Callee+" ") {
			ch.Name = b.Caller + "'s call " + ch.Name
		}
		checks = append(checks, ch)
	}
	for _, p := range [][2]Call{{c, b}, {b, c}} {
		own, other := p[0], p[1]
		checks = append(checks, crosstalkCheck(dir, t, own.Caller, own.Callee, other), crosstalkCheck(dir, t, own.Callee, own.Caller, other))
	}
	return checks
}

// crosstalkCheck checks the recording of ua, whose peer is peer, against
// the tones of other's UAs.
func crosstalkCheck(dir string, t topology.Topology, ua, peer string, other Call) Check {
	ch := Check{Name: ua + " crosstalk"}
	_, s, err := wav.Read(filepath.Join(dir, ua, "out/rec.wav"))
	p, perr := t.UA(peer)
	if ch.Err = errors.Join(err, perr); ch.Err != nil {
		return ch
	}
	for _, name := range []string{other.Caller, other.Callee} {
		o, err := t.UA(name)
		if err == nil {
			err = CheckTone(s, tone.Frequencies[p.Tone], tone.Frequencies[o.Tone], ToneAmplitude)
		}
		ch.Err = errors.Join(ch.Err, err)
	}
	return ch
}

// callChecks are Analyze's checks of call c on udps, the capture's
// datagrams, which a read error readErr cut short.
func callChecks(dir string, t topology.Topology, c Call, udps []capture.UDP, st capture.Stats, readErr error) []Check {
	var checks []Check
	for _, ua := range []string{c.Caller, c.Callee} {
		for _, ch := range append(CheckUA(filepath.Join(dir, ua, "out")), CheckPolls(filepath.Join(dir, ua, "out")), checkAnchors(filepath.Join(dir, ua, "out"))) {
			ch.Name = ua + " " + ch.Name
			checks = append(checks, ch)
		}
	}
	// Each recording must hold the tone Prepare gave the peer.
	caller, callee, callErr := c.check(t)
	checks = append(checks, toneCheck(dir, c.Caller, callee, caller, callErr, 0), toneCheck(dir, c.Callee, caller, callee, callErr, 0))

	legs, sip := CheckSIP(udps, t, c)
	klog, logErr := os.ReadFile(filepath.Join(dir, "logs", containerName(t, "kamailio")+".log"))
	ng := CheckNG(udps, t, c, klog)
	seen := slices.Concat(sip, CheckRTP(udps, st, t, c, legs), ng)
	for i := range seen {
		switch {
		case seen[i].Name == kamailioLogCheck:
			if logErr != nil {
				seen[i].Err = logErr
			} else if cut := LogCut(klog); t.G2 && cut != nil && (seen[i].Err == nil || !strings.Contains(seen[i].Err.Error(), "kamailio logged ")) {
				// The lost part may have G2-READY, or a line that fails it.
				seen[i].Err, seen[i].Detail = errors.New("not judged"), "void: "+cut.Error()
			}
		case readErr != nil:
			seen[i].Err = fmt.Errorf("capture not read: %w", readErr)
		}
	}
	// A capture that dropped packets cannot show that none broke a rule.
	stderr, _ := os.ReadFile(filepath.Join(dir, "capture/tcpdump.stderr"))
	if m := kernelDrops.FindSubmatch(stderr); m != nil && string(m[1]) != "0" {
		for i := range seen {
			if seen[i].Err == nil && slices.Contains(notSeen, seen[i].Name) {
				seen[i].Err, seen[i].Detail = errors.New("not judged"), "void: the capture dropped "+string(m[1])+" packets"
			}
		}
	}
	return append(checks, seen...)
}

// notSeen are the checks that pass when the capture holds no packet
// breaking their rule.
var notSeen = []string{"sip no failure response", "sip no early body", "sip one invite transaction",
	"sip no stray message", "rtp no direct path", "rtp no other relay", "ng other relays"}

// AnalyzePortBlock is Analyze with the callee's tone checked before the
// block, the only time it hears the caller.
func AnalyzePortBlock(dir string, t topology.Topology, c Call) []Check {
	checks := Analyze(dir, t, c)
	caller, callee, err := c.check(t)
	i := slices.IndexFunc(checks, func(ch Check) bool { return ch.Name == c.Callee+" tone" })
	checks[i] = toneCheck(dir, c.Callee, caller, callee, err, InjectAfter)
	return checks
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
	if c := fragmentsCaveat(dir); c != "" {
		frags.Detail += "; " + c
	}
	return []Check{listening, stopped, drops, read, frags, linkStatsCheck(dir)}
}

// fragCounters are the IPv4 reassembly and fragmentation counters of
// /proc/net/snmp.
var fragCounters = []string{"ReasmReqds", "ReasmOKs", "ReasmFails", "FragOKs", "FragFails", "FragCreates"}

// fragmentsCaveat says why the capture's fragments are analyzer input only,
// or is "" when the fragCounters of the bridge's network namespace did not
// change during the capture. In a test on 2026-12-06, after a rootless
// network with NAT had been set up, that namespace reassembled fragments
// crossing an internal bridge before the capture and cut them again toward
// the receiver.
func fragmentsCaveat(dir string) string {
	var ip [2]map[string]string
	for i, name := range snmpFiles {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			ip[i], err = ipCounters(name, b)
		}
		if err != nil {
			return "analyzer input only: whether the bridge's network namespace reassembled fragments is not known: " + err.Error()
		}
	}
	// A decrease counts too: in one namespace they only go up.
	var changed []string
	for _, k := range fragCounters {
		if ip[0][k] != ip[1][k] {
			changed = append(changed, fmt.Sprintf("%s %s to %s", k, ip[0][k], ip[1][k]))
		}
	}
	if len(changed) == 0 {
		return ""
	}
	return "analyzer input only: the IPv4 reassembly and fragmentation counters of the bridge's network namespace changed " +
		"during the capture (" + strings.Join(changed, ", ") + "), so the capture may show reassembled datagrams " +
		"instead of the fragments sent, and the receiver may get them cut again"
}

// ipCounters maps the names in the Ip header line of /proc/net/snmp to the
// values in the Ip line after it; errors name file. It fails if one of
// fragCounters is missing.
func ipCounters(file string, snmp []byte) (map[string]string, error) {
	var rows [][]string
	for l := range strings.Lines(string(snmp)) {
		if f := strings.Fields(l); len(f) > 0 && f[0] == "Ip:" {
			rows = append(rows, f[1:])
		}
	}
	if len(rows) != 2 || len(rows[0]) != len(rows[1]) {
		return nil, fmt.Errorf("%s: want one Ip header and one Ip value line", file)
	}
	m := map[string]string{}
	for i, k := range rows[0] {
		m[k] = rows[1][i]
	}
	for _, k := range fragCounters {
		if _, ok := m[k]; !ok {
			return nil, fmt.Errorf("%s: no %s", file, k)
		}
	}
	return m, nil
}

// toneCheck checks ua's recording, up to until if that is not zero, for
// peer's tone and against own's; callErr, from Call.check, fails it. The
// run directory does not record the tone yet, so the floor is that of
// ToneAmplitude.
func toneCheck(dir, ua string, peer, own topology.UA, callErr error, until time.Duration) Check {
	_, s, err := wav.Read(filepath.Join(dir, ua, "out/rec.wav"))
	if n := int(until.Seconds() * sampleRate); n > 0 && len(s) > n {
		s = s[:n]
	}
	if err = errors.Join(callErr, err); err == nil {
		err = CheckTone(s, tone.Frequencies[peer.Tone], tone.Frequencies[own.Tone], ToneAmplitude)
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
