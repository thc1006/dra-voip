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
