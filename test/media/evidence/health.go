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

// Package evidence judges the evidence a G0 run collects.
package evidence

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// maxGap is the longest the control traffic may pause at a capture point.
const maxGap = 100 * time.Millisecond

// CaptureFacts is what a run knows about one capture point's tcpdump.
type CaptureFacts struct {
	// ListeningAt is when tcpdump printed "listening on".
	ListeningAt time.Time
	// CallStartAt is the call's first INVITE, ConnectAt the ACK to the callee,
	// zero if the call did not connect, and IntervalEnd the first BYE.
	CallStartAt, ConnectAt, IntervalEnd time.Time
	// SignalAt is when the run signaled tcpdump, zero if it never did.
	SignalAt                 time.Time
	LastPacketAt             time.Time
	CaptureStart, CaptureEnd time.Time
	Signal                   string
	ExitCode                 int
	ImmediateMode            bool
	// StatsPrinted is whether tcpdump printed its statistics on the way out,
	// TailComplete whether the pcap ends with a whole record.
	StatsPrinted, TailComplete bool
	// CarriesSIP is whether SIP passes the point; InviteAndOK and RTPBothWays
	// whether the capture holds the call's INVITE and its 200 OK, and RTP in
	// both directions.
	CarriesSIP, InviteAndOK, RTPBothWays bool
	// KernelDrops is nil if tcpdump did not print it.
	KernelDrops *int
	// Lost is why the pcap may lack a datagram that tcpdump captured.
	Lost string
	// Control holds the capture time of each packet of the control traffic.
	Control []time.Time
}

// Gap is a pause in the control traffic.
type Gap struct {
	From, To time.Time
}

// Health is whether a capture point meets the conditions for evidence from
// packets it did not see.
type Health struct {
	ReadyOK, StopOK, DropsOK bool
	// Gaps are the control traffic's pauses from the connect to the first
	// BYE, where the intervals judgments need end.
	Gaps    []Gap
	Reasons []string
}

// Assess checks a capture point. It is ready if tcpdump listened before the
// first INVITE and the capture holds the call: its INVITE and 200 OK where SIP
// passes, else RTP both ways. It stopped normally if tcpdump, in immediate
// mode, got SIGINT or SIGTERM at least a second after the first BYE, wrote a
// packet after that BYE, printed its statistics, exited 0 and left a whole
// pcap that runs past the BYE. Its drops are known if tcpdump printed 0
// kernel drops and the pcap lacks nothing it captured.
func Assess(f CaptureFacts) Health {
	var ready, stop []string
	if f.ListeningAt.IsZero() || !f.ListeningAt.Before(f.CallStartAt) {
		ready = append(ready, "not listening before the first INVITE")
	}
	switch {
	case f.CarriesSIP && !f.InviteAndOK:
		ready = append(ready, "no INVITE and 200 OK")
	case !f.CarriesSIP && !f.RTPBothWays:
		ready = append(ready, "no RTP both ways")
	}
	for _, c := range []struct {
		bad  bool
		what string
	}{
		{f.IntervalEnd.IsZero(), "no BYE"},
		{!f.IntervalEnd.IsZero() && f.ConnectAt.After(f.IntervalEnd), "connected after the BYE"},
		{f.CaptureEnd.Before(f.IntervalEnd), "capture ended before the BYE"},
		{f.Signal != "SIGINT" && f.Signal != "SIGTERM", fmt.Sprintf("signal %q", f.Signal)},
		{!f.ImmediateMode, "no immediate mode"},
		{f.SignalAt.IsZero(), "not signaled"},
		{!f.SignalAt.IsZero() && f.SignalAt.Before(f.IntervalEnd.Add(time.Second)), "signaled less than a second after the BYE"},
		{!f.LastPacketAt.After(f.IntervalEnd), "no packet after the BYE"},
		{!f.StatsPrinted, "no statistics"},
		{!f.TailComplete, "incomplete last record"},
		{f.ExitCode != 0, fmt.Sprintf("exit code %d", f.ExitCode)},
	} {
		if c.bad {
			stop = append(stop, c.what)
		}
	}
	h := Health{ReadyOK: len(ready) == 0, StopOK: len(stop) == 0, DropsOK: f.KernelDrops != nil && *f.KernelDrops == 0 && f.Lost == ""}
	if !h.ReadyOK {
		h.Reasons = append(h.Reasons, "observation-requirement/capture-ready: "+strings.Join(ready, "; "))
	}
	if !h.StopOK {
		h.Reasons = append(h.Reasons, "observation-requirement/capture-stop: "+strings.Join(stop, "; "))
	}
	switch {
	case f.KernelDrops == nil:
		h.Reasons = append(h.Reasons, "observation-requirement/capture-drops: kernel drops unknown")
	case *f.KernelDrops != 0:
		h.Reasons = append(h.Reasons, fmt.Sprintf("observation-requirement/capture-drops: %d dropped by the kernel", *f.KernelDrops))
	case f.Lost != "":
		h.Reasons = append(h.Reasons, "observation-requirement/capture-drops: the pcap "+f.Lost)
	}
	if !f.ConnectAt.IsZero() && f.IntervalEnd.After(f.ConnectAt) {
		h.Gaps = ControlGaps(f.Control, f.ConnectAt, f.IntervalEnd)
	}
	return h
}

// ControlGaps returns the pauses of over 100 ms in times between from and to,
// counting the stretches from from to the first time and from the last to
// to. Times outside [from, to] do not count.
func ControlGaps(times []time.Time, from, to time.Time) []Gap {
	sorted := slices.Clone(times)
	slices.SortFunc(sorted, time.Time.Compare)
	var gaps []Gap
	prev := from
	for _, t := range sorted {
		if t.Before(from) || t.After(to) {
			continue
		}
		if t.Sub(prev) > maxGap {
			gaps = append(gaps, Gap{From: prev, To: t})
		}
		prev = t
	}
	if to.Sub(prev) > maxGap {
		gaps = append(gaps, Gap{From: prev, To: to})
	}
	return gaps
}

// Complete reports whether the capture point is whole over [from, to], the
// interval a judgment that it saw no packet needs: it is ready, stopped
// normally and knows its drops, and the control traffic does not pause for
// over 100 ms within the interval. Only the part of a pause inside the
// interval counts. If not, it says why.
func (h Health) Complete(from, to time.Time) (bool, []string) {
	ok, why := h.ReadyOK && h.StopOK && h.DropsOK, slices.Clone(h.Reasons)
	for _, g := range h.Gaps {
		start, end := latest(g.From, from), earliest(g.To, to)
		if end.Sub(start) > maxGap {
			ok = false
			why = append(why, fmt.Sprintf("observation-requirement/capture-continuity: no control packet from %s to %s",
				start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano)))
		}
	}
	return ok, why
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
