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

package g2

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	mediag2 "github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// sipHop is the SIP of one hop of a call in a capture: the messages
// between ua and Kamailio, in the order captured, each with its sender and
// its time.
type sipHop struct {
	ua   netip.AddrPort
	msgs []sipua.Msg
	from []netip.AddrPort
	at   []time.Time
}

// timers returns why m asks for session timers (RFC 4028): a
// Session-Expires or Min-SE header, or timer in Supported or Require.
func timers(m sipua.Msg) []string {
	var why []string
	for _, h := range []string{"session-expires", "min-se"} {
		if v := m.All(h); len(v) > 0 {
			why = append(why, fmt.Sprintf("%s %q", h, v))
		}
	}
	for _, h := range []string{"supported", "require"} {
		for _, v := range m.All(h) {
			if slices.ContainsFunc(strings.Split(v, ","), func(o string) bool { return strings.EqualFold(strings.TrimSpace(o), "timer") }) {
				why = append(why, fmt.Sprintf("%s %q", h, v))
			}
		}
	}
	return why
}

// isInvite2xx reports whether m is a 2xx response to an INVITE.
func isInvite2xx(m sipua.Msg) bool {
	f := strings.Fields(m.Get("cseq"))
	return strings.HasPrefix(m.Start, "SIP/2.0 2") && len(f) == 2 && f[1] == "INVITE"
}

// lost returns why a capture read with st may lack datagrams.
func lost(st capture.Stats) []string {
	var why []string
	if st.Truncated > 0 || st.FragmentsDropped > 0 {
		why = append(why, fmt.Sprintf("the capture lost datagrams: %d frames cut short, %d fragments not put together", st.Truncated, st.FragmentsDropped))
	}
	if st.IncompleteTail {
		why = append(why, "the capture ends inside a record")
	}
	return why
}

// sessionTimers judges M15-MVP's m15-session-timers on the hops of a
// call, the caller's first and the callee's second, read with st: it is
// void for voids, when the capture may have missed a message or a hop has
// no INVITE and 2xx, and fails for each message that asks for session
// timers, on either side of Kamailio.
func sessionTimers(hops [2]sipHop, st capture.Stats, voids []string) g1.Observation {
	var fails []string
	voids = append(voids, lost(st)...)
	for i, h := range hops {
		if !slices.ContainsFunc(h.msgs, func(m sipua.Msg) bool { return strings.HasPrefix(m.Start, "INVITE ") }) ||
			!slices.ContainsFunc(h.msgs, isInvite2xx) {
			voids = append(voids, fmt.Sprintf("hop %d, %s and Kamailio, has no INVITE and 2xx", i+1, h.ua))
		}
		for j, m := range h.msgs {
			if why := timers(m); len(why) > 0 {
				fails = append(fails, fmt.Sprintf("%q from %s on hop %d has %s", m.Start, h.from[j], i+1, strings.Join(why, ", ")))
			}
		}
	}
	return g1.NewObservation("m15-session-timers", fails, voids)
}

// splitter splits the SIP in udps between Kamailio k and PathCall's caller
// and callee in t. Its error names the messages that do not parse, which
// it leaves out.
type splitter func(udps []capture.UDP, t topology.Topology, k netip.AddrPort) ([2]sipHop, error)

// hopsOf is the splitter for a caller at t's SIP port.
func hopsOf(udps []capture.UDP, t topology.Topology, k netip.AddrPort) ([2]sipHop, error) {
	return hopsAt(udps, t, k, t.SIPPort)
}

// hopsAt is hopsOf with the caller at port, which a NAT may give it.
func hopsAt(udps []capture.UDP, t topology.Topology, k netip.AddrPort, port uint16) ([2]sipHop, error) {
	var hops [2]sipHop
	var errs []error
	for i, name := range []string{PathCall.Caller, PathCall.Callee} {
		j := slices.IndexFunc(t.UAs, func(u topology.UA) bool { return u.Name == name })
		if j < 0 {
			return hops, fmt.Errorf("the topology has no UA %s", name)
		}
		hops[i].ua = netip.AddrPortFrom(t.UAs[j].IP, t.SIPPort)
	}
	hops[0].ua = netip.AddrPortFrom(hops[0].ua.Addr(), port)
	for _, u := range udps {
		for i := range hops {
			h := &hops[i]
			if u.Src != h.ua && u.Dst != h.ua || u.Src != k && u.Dst != k {
				continue
			}
			if _, err := sipmsg.Parse(u.Payload); errors.Is(err, sipmsg.ErrKeepAlive) {
				continue
			}
			m, err := sipua.Parse(u.Payload)
			if err != nil {
				errs = append(errs, fmt.Errorf("SIP from %s at %s: %w", u.Src, u.At, err))
				continue
			}
			h.msgs, h.from, h.at = append(h.msgs, m), append(h.from, u.Src), append(h.at, u.At)
		}
	}
	return hops, errors.Join(errs...)
}

// bridgeWhole returns why the bridge capture of r, which holds frames
// frames, may lack part of the call.
func bridgeWhole(r runjson.Run, frames int) error {
	i := slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return c.ID == "bridge" })
	k := slices.IndexFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == "bridge" })
	if i < 0 || k < 0 {
		return errors.New("run.json has no health of the bridge capture")
	}
	if h := r.CaptureHealth[k]; !h.Ready.OK || !h.Stop.OK || !h.Drops.OK {
		return errors.New("the bridge capture was not ready, stopped early or dropped packets")
	}
	captured, err := g0a.TcpdumpStats(string(r.Captures[i].Stderr), nil)
	if err == nil && captured != frames {
		err = fmt.Errorf("tcpdump captured %d frames, bridge.pcap holds %d", captured, frames)
	}
	return err
}

// callTimers judges m15-session-timers from the bridge capture of r, the
// formal M01 run in call, whose UAs run pjsua with --use-timer=0. A
// capture that cannot be read, or not in full, voids it.
func callTimers(call string, r runjson.Run) g1.Observation {
	hops, st, voids, err := bridgeHops(call, r, hopsOf)
	if err != nil {
		return g1.NewObservation("m15-session-timers", nil, []string{err.Error()})
	}
	return sessionTimers(hops, st, voids)
}

// bridgeHops reads the hops of r's call from its bridge capture in call, by
// split, how the capture read, and why it may lack part of the call.
func bridgeHops(call string, r runjson.Run, split splitter) (hops [2]sipHop, st capture.Stats, voids []string, err error) {
	var t topology.Topology
	err = ReadJSON(call, "topology.json", &t)
	udps, st, rerr := capture.ReadUDP(filepath.Join(call, "capture", "bridge.pcap"))
	if err = errors.Join(err, rerr); err != nil {
		return hops, st, nil, errors.New(g0a.MaskText(call, err.Error()))
	}
	hops, err = split(udps, t, netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort))
	for _, err := range []error{err, bridgeWhole(r, st.Frames)} {
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	return hops, st, voids, nil
}

// M15 returns M15-MVP's run of the call that r, a judged formal run of
// M01 in call, made: r with case ID M15-MVP, no variant and only the
// judgment of callTimers, with what mediag2.KeepGuards adds and the
// verdict mediag2.Derived gives. A run that did not start or has no UAs
// keeps r's verdict.
func M15(call string, r runjson.Run) (runjson.Run, error) {
	if r.CaseID != "M01" || r.Purpose != "formal" || r.Verdict == nil {
		return runjson.Run{}, fmt.Errorf("run %s is not a judged formal run of M01", r.RunID)
	}
	m := r
	m.CaseID, m.Variant, m.Judgments = "M15-MVP", "", nil
	if len(r.NotStarted) > 0 || r.Uncalled() {
		return m, nil
	}
	m.Judgments = []runjson.Judgment{Observed(callTimers(call, r), "packets", r, "bridge-pcap")}
	mediag2.KeepGuards(&m, r)
	m.Verdict = mediag2.Derived(m, r.Verdict, "M15-MVP judgment")
	return m, nil
}

// Observed is o as a judgment of kind kind over run r, on those of the files
// evidence that r has. run.json takes each reason once, and a message that
// was sent again gives the same one.
func Observed(o g1.Observation, kind runjson.JudgmentKind, r runjson.Run, evidence ...runjson.ID) runjson.Judgment {
	j := runjson.Judgment{ID: runjson.ID(o.Kind), Kind: kind, Result: o.Result, EvidenceFrom: &r.Start, EvidenceTo: &r.End}
	for _, why := range o.Reasons {
		key, text, _ := strings.Cut(string(why), ": ")
		if n := reason(key, errors.New(text)); !slices.Contains(j.Reasons, n) {
			j.Reasons = append(j.Reasons, n)
		}
	}
	for _, id := range evidence {
		if slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == id }) {
			j.Evidence = append(j.Evidence, id)
		}
	}
	j.MaintenanceSensitive = runjson.Sensitive(j)
	return j
}
