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

package judge_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/judge"
)

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func sec(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }

// facts is a capture point that is whole from the INVITE at 0 s, the ACK
// at 1 s and the first BYE at 20 s, with control traffic every 20 ms from
// 1 s to 21 s unless control is false.
func facts(control bool) evidence.CaptureFacts {
	zero := 0
	f := evidence.CaptureFacts{
		ListeningAt: sec(-1), CallStartAt: sec(0), ConnectAt: sec(1), IntervalEnd: sec(20),
		SignalAt: sec(22), LastPacketAt: sec(21), CaptureStart: sec(-1), CaptureEnd: sec(22),
		Signal: "SIGINT", ImmediateMode: true, StatsPrinted: true, TailComplete: true,
		CarriesSIP: true, InviteAndOK: true, KernelDrops: &zero,
	}
	for t := sec(1); control && !t.After(sec(21)); t = t.Add(20 * time.Millisecond) {
		f.Control = append(f.Control, t)
	}
	return f
}

func TestIntervals(t *testing.T) {
	if got, want := judge.ArrivalInterval(sec(8), 20*time.Millisecond, sec(20)), (judge.Interval{From: sec(8.02), To: sec(20)}); got != want {
		t.Errorf("arrival %v, want %v", got, want)
	}
	if got, want := judge.DeliveryInterval(sec(8), sec(20)), (judge.Interval{From: sec(8), To: sec(20)}); got != want {
		t.Errorf("delivery %v, want %v", got, want)
	}
	if got, want := judge.CallInterval(sec(1), sec(20)), (judge.Interval{From: sec(1), To: sec(20)}); got != want {
		t.Errorf("call %v, want %v", got, want)
	}
}

// TestPointWhole checks a capture point over the interval a judgment needs.
func TestPointWhole(t *testing.T) {
	drop := facts(true)
	one := 1
	drop.KernelDrops = &one
	gappy := facts(true)
	gappy.Control = slices.DeleteFunc(gappy.Control, func(c time.Time) bool { return c.After(sec(9.9)) && c.Before(sec(10.2)) })
	need := judge.ArrivalInterval(sec(8), 20*time.Millisecond, sec(20))
	for _, tc := range []struct {
		name string
		f    evidence.CaptureFacts
		need judge.Interval
		want []string
	}{
		{"whole", facts(true), need, nil},
		{"a kernel drop", drop, need, []string{"observation-requirement/capture-drops: 1 dropped by the kernel"}},
		{"a pause in the interval", gappy, need, []string{"observation-requirement/capture-continuity: no control packet from 2026-12-07T12:00:09.9Z to 2026-12-07T12:00:10.2Z"}},
		{"a pause before it", gappy, judge.Interval{From: sec(10.2), To: sec(20)}, nil},
		{"a BYE before the interval", facts(true), judge.ArrivalInterval(sec(20), 20*time.Millisecond, sec(19.5)),
			[]string{"observation-requirement/capture-continuity: the interval needed ends before it starts"}},
		{"a one-moment interval", facts(true), judge.Interval{From: sec(10), To: sec(10)}, nil},
	} {
		p := judge.Point{ID: "bridge", Health: evidence.Assess(tc.f), Need: tc.need}
		ok, why, note := p.Check()
		if ok != (tc.want == nil) || !slices.Equal(why, tc.want) || note != "" {
			t.Errorf("%s: ok %v, %q, note %q, want %q", tc.name, ok, why, note, tc.want)
		}
	}
}

// TestNoControlUsesMarkers checks a point with no control traffic, as in a
// call to a wrong advertised address, by the markers sent before the
// connect and after the first BYE.
func TestNoControlUsesMarkers(t *testing.T) {
	h := evidence.Assess(facts(false))
	need := judge.CallInterval(sec(1), sec(20))
	note := "markers before and after the interval stand in for control traffic"
	for _, tc := range []struct {
		name string
		m    judge.Markers
		want []string
	}{
		{"both", judge.Markers{Before: sec(0.5), After: sec(20.5)}, nil},
		{"no marker after", judge.Markers{Before: sec(0.5)}, []string{"observation-requirement/capture-markers: no marker after the interval"}},
		{"marker before at its start", judge.Markers{Before: sec(1), After: sec(20.5)}, []string{"observation-requirement/capture-markers: no marker before the interval"}},
		{"marker after at its end", judge.Markers{Before: sec(0.5), After: sec(20)}, []string{"observation-requirement/capture-markers: no marker after the interval"}},
		{"none", judge.Markers{}, []string{"observation-requirement/capture-markers: no marker before the interval; no marker after the interval"}},
	} {
		m := tc.m
		p := judge.Point{ID: "bridge", Health: h, Need: need, Markers: &m}
		ok, why, got := p.Check()
		if ok != (tc.want == nil) || !slices.Equal(why, tc.want) || got != note {
			t.Errorf("%s: ok %v, %q, note %q, want %q", tc.name, ok, why, got, tc.want)
		}
	}
	if ok, _, _ := (judge.Point{ID: "bridge", Health: h, Need: need}).Check(); ok {
		t.Errorf("no control and no markers: whole, want a pause")
	}
	drop := facts(false)
	one := 1
	drop.KernelDrops = &one
	p := judge.Point{ID: "bridge", Health: evidence.Assess(drop), Need: need, Markers: &judge.Markers{Before: sec(0.5), After: sec(20.5)}}
	if ok, why, _ := p.Check(); ok || !slices.Equal(why, []string{"observation-requirement/capture-drops: 1 dropped by the kernel"}) {
		t.Errorf("markers with a kernel drop: ok %v, %q", ok, why)
	}
}

var dir = judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}

// TestNotSeen combines what a negative column saw with its capture points.
func TestNotSeen(t *testing.T) {
	drop := facts(true)
	one := 1
	drop.KernelDrops = &one
	need := judge.ArrivalInterval(sec(8), 20*time.Millisecond, sec(20))
	whole := judge.Point{ID: "bridge", Health: evidence.Assess(facts(true)), Need: need, Parse: judge.Parse{Path: "capture/bridge.pcap", UnparsedSIP: 2}}
	dropped := whole
	dropped.Health = evidence.Assess(drop)
	dropVoid := judge.Judgment{Direction: dir, Kind: judge.CaptureCompleteness, Result: judge.Void,
		Reasons:  []string{"observation-requirement/capture-drops: 1 dropped by the kernel"},
		Evidence: []string{"bridge"}, EvidenceFrom: need.From, EvidenceTo: need.To,
		Parse: []judge.Parse{whole.Parse}}
	verdict := func(r judge.Result, reasons ...string) judge.Judgment {
		return judge.Judgment{Direction: dir, Kind: judge.NegativeArrival, Result: r, Reasons: reasons,
			Evidence: []string{"bridge"}, EvidenceFrom: need.From, EvidenceTo: need.To,
			Parse: []judge.Parse{whole.Parse}}
	}
	for _, tc := range []struct {
		name  string
		seen  judge.Seen
		point judge.Point
		want  []judge.Judgment
	}{
		{"nothing seen", judge.Seen{}, whole, []judge.Judgment{verdict(judge.Holds)}},
		{"a kernel drop and no late packet", judge.Seen{}, dropped, []judge.Judgment{dropVoid}},
		{"a kernel drop and a late packet", judge.Seen{Definite: 1}, dropped,
			[]judge.Judgment{verdict(judge.Fail, "acceptance-limit/d-dir: packets that break the rule: 1"), dropVoid}},
		{"uncertain packets", judge.Seen{Uncertain: 2}, whole,
			[]judge.Judgment{verdict(judge.Void, "observation-requirement/uncertain-packets: packets the rule cannot place: 2")}},
		{"a violation and uncertain packets", judge.Seen{Definite: 1, Uncertain: 2}, whole,
			[]judge.Judgment{verdict(judge.Fail, "acceptance-limit/d-dir: packets that break the rule: 1")}},
	} {
		got := judge.NotSeen(judge.NegativeArrival, dir, tc.seen, []judge.Point{tc.point})
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
		}
	}
}

// TestNotSeenPoints judges by two capture points: the check spans both
// intervals, and only the point that is not whole gives a void.
func TestNotSeenPoints(t *testing.T) {
	drop := facts(true)
	one := 1
	drop.KernelDrops = &one
	recv := judge.Point{ID: "recv", Health: evidence.Assess(facts(true)), Need: judge.DeliveryInterval(sec(8), sec(21)), Parse: judge.Parse{Path: "recv.pcap"}}
	send := judge.Point{ID: "send", Health: evidence.Assess(drop), Need: judge.DeliveryInterval(sec(7.5), sec(20.5)), Parse: judge.Parse{Path: "send.pcap", Unreassembled: 3}}
	got := judge.NotSeen(judge.NegativeDelivery, dir, judge.Seen{Definite: 1}, []judge.Point{recv, send})
	if len(got) != 2 {
		t.Fatalf("%+v, want a fail and a void", got)
	}
	f, v := got[0], got[1]
	if want := []string{"content/negative-delivery: packets that break the rule: 1"}; !slices.Equal(f.Reasons, want) {
		t.Errorf("delivery fail %q, want %q", f.Reasons, want)
	}
	if f.Result != judge.Fail || !slices.Equal(f.Evidence, []string{"recv", "send"}) || f.EvidenceFrom != sec(7.5) || f.EvidenceTo != sec(21) {
		t.Errorf("fail %+v, want both points from 7.5 s to 21 s", f)
	}
	if v.Kind != judge.CaptureCompleteness || !slices.Equal(v.Evidence, []string{"send"}) || v.EvidenceFrom != sec(7.5) || v.EvidenceTo != sec(20.5) {
		t.Errorf("void %+v, want the sending point alone", v)
	}
	parse := []judge.Parse{recv.Parse, send.Parse}
	if !slices.Equal(f.Parse, parse) || !slices.Equal(v.Parse, parse) {
		t.Errorf("parse counts %+v and %+v, want %+v on both", f.Parse, v.Parse, parse)
	}
}

// TestNotSeenLateInjection voids a point whose need ends before it starts,
// as when a stop came 40 s after the BYE, with its evidence running from
// the BYE to the stop, which run.json needs.
func TestNotSeenLateInjection(t *testing.T) {
	p := judge.Point{ID: "bridge", Health: evidence.Assess(facts(true)), Need: judge.ArrivalInterval(sec(60), 20*time.Millisecond, sec(20))}
	for _, j := range judge.NotSeen(judge.NegativeArrival, dir, judge.Seen{}, []judge.Point{p}) {
		if j.EvidenceTo.Before(j.EvidenceFrom) || j.EvidenceFrom != sec(20) || j.EvidenceTo != sec(60.02) {
			t.Errorf("%s %s from %v to %v, want from 20 s to 60.02 s", j.Kind, j.Result, j.EvidenceFrom, j.EvidenceTo)
		}
	}
}

// TestNotSeenMarkers judges a call to a wrong advertised address, which
// has no control traffic: nothing seen holds with both markers and is void
// without the one after.
func TestNotSeenMarkers(t *testing.T) {
	need := judge.CallInterval(sec(1), sec(20))
	p := judge.Point{ID: "bridge", Health: evidence.Assess(facts(false)), Need: need,
		Markers: &judge.Markers{Before: sec(0.5), After: sec(20.5)}}
	note := []string{"bridge: markers before and after the interval stand in for control traffic"}
	got := judge.NotSeen(judge.Packets, dir, judge.Seen{}, []judge.Point{p})
	if len(got) != 1 || got[0].Result != judge.Holds || !slices.Equal(got[0].Notes, note) {
		t.Errorf("both markers: %+v, want holds with the note", got)
	}
	p.Markers = &judge.Markers{Before: sec(0.5)}
	got = judge.NotSeen(judge.Packets, dir, judge.Seen{}, []judge.Point{p})
	if len(got) != 1 || got[0].Kind != judge.CaptureCompleteness || got[0].Result != judge.Void ||
		!slices.Equal(got[0].Reasons, []string{"observation-requirement/capture-markers: no marker after the interval"}) {
		t.Errorf("no marker after: %+v, want a capture-completeness void", got)
	}
}

// TestNotSeenNoPoints voids a check that names no capture point: nothing
// seen proves nothing without one.
func TestNotSeenNoPoints(t *testing.T) {
	void := judge.Judgment{Direction: dir, Kind: judge.CaptureCompleteness, Result: judge.Void,
		Reasons: []string{"observation-requirement/capture-ready: no capture point"}}
	if got := judge.NotSeen(judge.NegativeArrival, dir, judge.Seen{}, nil); !reflect.DeepEqual(got, []judge.Judgment{void}) {
		t.Errorf("nothing seen:\n got %+v\nwant %+v", got, []judge.Judgment{void})
	}
	got := judge.NotSeen(judge.NegativeArrival, dir, judge.Seen{Definite: 1}, nil)
	if len(got) != 2 || got[0].Result != judge.Fail || !reflect.DeepEqual(got[1], void) {
		t.Errorf("a violation: %+v, want a fail and the void", got)
	}
}

func TestUpto(t *testing.T) {
	if got, want := judge.Upto(sec(8), sec(20)), (judge.Interval{From: sec(8), To: sec(20)}); got != want {
		t.Errorf("Upto(8 s, 20 s) = %v, want %v", got, want)
	}
	if got, want := judge.Upto(sec(40), sec(19.5)), (judge.Interval{From: sec(40), To: sec(40)}); got != want {
		t.Errorf("Upto(40 s, 19.5 s) = %v, want %v, empty", got, want)
	}
}
