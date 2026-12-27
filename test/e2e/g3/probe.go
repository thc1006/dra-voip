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

package g3

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
)

// probeCaller and probeCallee are the UAs of a probe call.
const probeCaller, probeCallee = "ua-c", "ua-d"

// probeFrames is the media each UA of a probe must get from the other
// for the call to pass: one second of 20 ms frames.
const probeFrames = 50

// Probe is a short call that a run placed while a relay was added. Passed
// is when both UAs had begun to hear each other, zero for a call that did
// not pass, and To is where the caller and the callee sent their media.
type Probe struct {
	Name   string            `json:"name"`
	Start  time.Time         `json:"start"`
	Passed time.Time         `json:"passed,omitzero"`
	To     [2]netip.AddrPort `json:"to"`
}

// ReadProbes returns the calls that dir/probes.tsv lists by name and
// start, in its order, each judged from what its UAs wrote in
// dir/probes/NAME. The error names each call whose evidence is not whole;
// those are left out.
func ReadProbes(dir string) ([]Probe, error) {
	file := filepath.Join(dir, "probes.tsv")
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var ps []Probe
	var errs []error
	for line := range strings.Lines(string(b)) {
		name, start, _ := strings.Cut(line, "\t")
		start, whole := strings.CutSuffix(start, "\n")
		at, err := time.Parse(time.RFC3339Nano, start)
		if err != nil || !whole {
			errs = append(errs, fmt.Errorf("%s: line %q is not a name and a time", file, line))
			continue
		}
		p, err := readProbe(filepath.Join(dir, "probes", name))
		if err != nil {
			errs = append(errs, fmt.Errorf("probe %s: %w", name, err))
			continue
		}
		p.Name, p.Start = name, at
		ps = append(ps, p)
	}
	return ps, errors.Join(errs...)
}

// wholeLogs fails unless the UA that wrote dir left whole logs: sipua
// writes exit-status last, 0 or 1 when no log lacks a line.
func wholeLogs(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "exit-status"))
	if s := string(b); err == nil && s != "0\n" && s != "1\n" {
		err = fmt.Errorf("%s: exit-status %q: the logs may lack lines", dir, s)
	}
	return err
}

// readCall returns what the caller and the callee in dir got and sent.
func readCall(dir, caller, callee string) (in, out [2][]sip.Packet, err error) {
	for i, ua := range []string{caller, callee} {
		d := filepath.Join(dir, ua, "out")
		serr := wholeLogs(d)
		var ierr, oerr error
		in[i], ierr = sip.ReadPackets(filepath.Join(d, "rtp-in.tsv"))
		out[i], oerr = sip.ReadPackets(filepath.Join(d, "rtp-out.tsv"))
		err = errors.Join(err, serr, ierr, oerr)
	}
	return in, out, err
}

// readProbe judges the call in dir.
func readProbe(dir string) (Probe, error) {
	in, out, err := readCall(dir, probeCaller, probeCallee)
	if err != nil {
		return Probe{}, err
	}
	var p Probe
	atCallee, atCaller := matched(out[0], in[1]), matched(out[1], in[0])
	if len(atCallee) >= probeFrames && len(atCaller) >= probeFrames {
		p.Passed = atCallee[0].At
		if atCaller[0].At.After(p.Passed) {
			p.Passed = atCaller[0].At
		}
	}
	for i := range out {
		if len(out[i]) > 0 {
			p.To[i] = out[i][len(out[i])-1].To
		}
	}
	return p, nil
}

// matched returns the packets of in that are of out, each once.
func matched(out, in []sip.Packet) []sip.Packet {
	type frame struct {
		seq uint16
		sum string
	}
	sent := map[frame]bool{}
	for _, p := range out {
		sent[frame{p.Seq, p.Sum}] = true
	}
	var ps []sip.Packet
	for _, p := range in {
		f := frame{p.Seq, p.Sum}
		if sent[f] {
			delete(sent, f) // a duplicate counts once
			ps = append(ps, p)
		}
	}
	return ps
}

// Media is the address and the ports on which a relay takes media.
type Media struct {
	IP         netip.Addr
	Start, End uint16
}

// ParseMedia parses IP:START-END.
func ParseMedia(s string) (Media, error) {
	first, last, _ := strings.Cut(s, "-")
	from, err := netip.ParseAddrPort(first)
	end, eerr := strconv.ParseUint(last, 10, 16)
	if err := errors.Join(err, eerr); err != nil {
		return Media{}, fmt.Errorf("%q is not IP:START-END: %w", s, err)
	}
	return Media{IP: from.Addr(), Start: from.Port(), End: uint16(end)}, nil
}

// has reports whether a is one of m's.
func (m Media) has(a netip.AddrPort) bool {
	return a.Addr() == m.IP && a.Port() >= m.Start && a.Port() <= m.End
}

// AddProbes sets e's Probe, the first of ps to pass that began after the
// request, and e's First, the first of those whose media went both ways
// through m, the added relay's.
func (e *Expansion) AddProbes(ps []Probe, m Media) {
	for _, p := range ps {
		if e.Accepted.IsZero() || p.Start.Before(e.Accepted) || p.Passed.IsZero() {
			continue
		}
		if e.Probe.IsZero() {
			e.Probe = p.Passed
		}
		if m.has(p.To[0]) && m.has(p.To[1]) {
			e.First = p.Passed
			return
		}
	}
}
