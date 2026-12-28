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

package evidence_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/evidence"
)

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

// good is a capture that meets every condition: tcpdump listens a second
// before the INVITE, the call connects at 2 s and sends its first BYE at
// 10 s, and the capture stops on SIGINT a second after it.
func good() evidence.CaptureFacts {
	return evidence.CaptureFacts{
		ListeningAt: at(0), CallStartAt: at(time.Second), ConnectAt: at(2 * time.Second),
		IntervalEnd: at(10 * time.Second), SignalAt: at(11 * time.Second), LastPacketAt: at(10*time.Second + time.Millisecond),
		CaptureStart: at(0), CaptureEnd: at(11*time.Second + 50*time.Millisecond),
		Signal: "SIGINT", ImmediateMode: true, StatsPrinted: true, TailComplete: true,
		CarriesSIP: true, InviteAndOK: true, KernelDrops: new(0),
	}
}

// check runs Assess on f changed by change and checks one of its oks and
// that a reason names item when it is false.
func check(t *testing.T, change func(*evidence.CaptureFacts), item string, ok func(evidence.Health) bool, want bool) {
	t.Helper()
	f := good()
	change(&f)
	h := evidence.Assess(f)
	reason := "observation-requirement/" + item + ": "
	var named bool
	for _, r := range h.Reasons {
		named = named || strings.HasPrefix(r, reason)
	}
	if ok(h) != want || named == want {
		t.Errorf("got %+v; want ok %v and a %s reason only when not", h, want, item)
	}
}

func ready(h evidence.Health) bool { return h.ReadyOK }

func TestAssessReady(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*evidence.CaptureFacts)
		want   bool
	}{
		{"good", func(*evidence.CaptureFacts) {}, true},
		{"listening after the INVITE", func(f *evidence.CaptureFacts) { f.ListeningAt = at(1500 * time.Millisecond) }, false},
		{"listening at the INVITE", func(f *evidence.CaptureFacts) { f.ListeningAt = f.CallStartAt }, false},
		{"never listening", func(f *evidence.CaptureFacts) { f.ListeningAt = time.Time{} }, false},
		{"no INVITE and 200 OK", func(f *evidence.CaptureFacts) { f.InviteAndOK = false }, false},
		{"no SIP, RTP one way", func(f *evidence.CaptureFacts) { f.CarriesSIP, f.InviteAndOK = false, false }, false},
		{"no SIP, RTP both ways", func(f *evidence.CaptureFacts) { f.CarriesSIP, f.InviteAndOK, f.RTPBothWays = false, false, true }, true},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, tc.change, "capture-ready", ready, tc.want) })
	}
}

func stopped(h evidence.Health) bool { return h.StopOK }

// TestStopNotNormalFacts breaks one condition of a normal stop at a time.
func TestStopNotNormalFacts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*evidence.CaptureFacts)
		want   bool
	}{
		{"SIGINT a second after the BYE", func(*evidence.CaptureFacts) {}, true},
		{"SIGTERM", func(f *evidence.CaptureFacts) { f.Signal = "SIGTERM" }, true},
		{"SIGKILL", func(f *evidence.CaptureFacts) { f.Signal = "SIGKILL" }, false},
		{"no immediate mode", func(f *evidence.CaptureFacts) { f.ImmediateMode = false }, false},
		{"signal 999 ms after the BYE", func(f *evidence.CaptureFacts) { f.SignalAt = at(10*time.Second + 999*time.Millisecond) }, false},
		{"last packet at the BYE", func(f *evidence.CaptureFacts) { f.LastPacketAt = f.IntervalEnd }, false},
		{"no statistics", func(f *evidence.CaptureFacts) { f.StatsPrinted = false }, false},
		{"incomplete tail", func(f *evidence.CaptureFacts) { f.TailComplete = false }, false},
		{"exit code 1", func(f *evidence.CaptureFacts) { f.ExitCode = 1 }, false},
		{"tcpdump exited early", func(f *evidence.CaptureFacts) { f.SignalAt, f.Signal, f.ExitCode = time.Time{}, "", 1 }, false},
		{"no BYE", func(f *evidence.CaptureFacts) { f.IntervalEnd = time.Time{} }, false},
		{"not signaled", func(f *evidence.CaptureFacts) { f.SignalAt = time.Time{} }, false},
		{"no capture end", func(f *evidence.CaptureFacts) { f.CaptureEnd = time.Time{} }, false},
		{"capture ends before the BYE", func(f *evidence.CaptureFacts) { f.CaptureEnd = at(9 * time.Second) }, false},
		{"connect after the BYE", func(f *evidence.CaptureFacts) { f.ConnectAt = at(10*time.Second + time.Millisecond) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, tc.change, "capture-stop", stopped, tc.want) })
	}
}

func dropsOK(h evidence.Health) bool { return h.DropsOK }

func TestDropsUnknownFacts(t *testing.T) {
	check(t, func(f *evidence.CaptureFacts) { f.KernelDrops = nil }, "capture-drops", dropsOK, false)
	check(t, func(f *evidence.CaptureFacts) { f.KernelDrops = new(1) }, "capture-drops", dropsOK, false)
	check(t, func(f *evidence.CaptureFacts) { f.Lost = "has 1 frames cut short" }, "capture-drops", dropsOK, false)
	check(t, func(*evidence.CaptureFacts) {}, "capture-drops", dropsOK, true)
}

func TestControlGaps(t *testing.T) {
	ms := time.Millisecond
	// Out of order, with one packet before from and one after to; 150 to
	// 250 and 250 to 350 ms are exactly 100 ms apart.
	times := []time.Time{at(350 * ms), at(150 * ms), at(-5 * ms), at(250 * ms), at(450*ms + time.Microsecond), at(800 * ms), at(1100 * ms)}
	got := evidence.ControlGaps(times, at(0), at(time.Second))
	want := []evidence.Gap{
		{From: at(0), To: at(150 * ms)},
		{From: at(350 * ms), To: at(450*ms + time.Microsecond)},
		{From: at(450*ms + time.Microsecond), To: at(800 * ms)},
		{From: at(800 * ms), To: at(time.Second)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	if got := evidence.ControlGaps(nil, at(0), at(time.Second)); !reflect.DeepEqual(got, []evidence.Gap{{From: at(0), To: at(time.Second)}}) {
		t.Errorf("no control packets: got %v", got)
	}
}

// TestAssessGaps measures the control traffic's gaps from the callee's ACK,
// as the receiving UA sends none before, to the first BYE, where the
// intervals judgments need end.
func TestAssessGaps(t *testing.T) {
	f := good()
	f.Control = []time.Time{at(time.Second), at(2 * time.Second), at(5 * time.Second), at(10*time.Second + 500*time.Millisecond)}
	want := []evidence.Gap{{From: at(2 * time.Second), To: at(5 * time.Second)}, {From: at(5 * time.Second), To: f.IntervalEnd}}
	if got := evidence.Assess(f).Gaps; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	f.ConnectAt = time.Time{}
	if got := evidence.Assess(f).Gaps; got != nil {
		t.Errorf("a call that did not connect: got %v", got)
	}
}

// TestCompleteInterval asks whether the capture covers an interval from 5 s
// to the BYE at 10 s. Only the part of a pause inside the interval counts.
func TestCompleteInterval(t *testing.T) {
	every := func(from, to time.Duration) []time.Time {
		var times []time.Time
		for d := from; d <= to; d += 20 * time.Millisecond {
			times = append(times, at(d))
		}
		return times
	}
	for _, tc := range []struct {
		name    string
		change  func(*evidence.CaptureFacts)
		ok      bool
		reasons []string
	}{
		{"last control packet 20 ms before the BYE", func(f *evidence.CaptureFacts) {
			f.Control = every(2*time.Second, 9980*time.Millisecond)
		}, true, nil},
		{"last control packet 120 ms before the BYE", func(f *evidence.CaptureFacts) {
			f.Control = every(2*time.Second, 9880*time.Millisecond)
		}, false, []string{"observation-requirement/capture-continuity: "}},
		{"a pause 20 ms into the interval", func(f *evidence.CaptureFacts) {
			f.Control = append(every(2*time.Second, 4900*time.Millisecond), every(5020*time.Millisecond, 11*time.Second)...)
		}, true, nil},
		{"a pause exactly 100 ms into the interval", func(f *evidence.CaptureFacts) {
			f.Control = append(every(2*time.Second, 4900*time.Millisecond), every(5100*time.Millisecond, 11*time.Second)...)
		}, true, nil},
		{"a pause 120 ms into the interval", func(f *evidence.CaptureFacts) {
			f.Control = append(every(2*time.Second, 4900*time.Millisecond), every(5120*time.Millisecond, 11*time.Second)...)
		}, false, []string{"observation-requirement/capture-continuity: "}},
		{"a pause in the middle", func(f *evidence.CaptureFacts) {
			f.Control = append(every(2*time.Second, 7*time.Second), every(7200*time.Millisecond, 11*time.Second)...)
		}, false, []string{"observation-requirement/capture-continuity: "}},
		{"a pause before the interval", func(f *evidence.CaptureFacts) {
			f.Control = append(every(2*time.Second, 3*time.Second), every(4*time.Second, 11*time.Second)...)
		}, true, nil},
		{"not ready", func(f *evidence.CaptureFacts) {
			f.Control = every(2*time.Second, 11*time.Second)
			f.InviteAndOK = false
		}, false, []string{"observation-requirement/capture-ready: "}},
		{"drops unknown", func(f *evidence.CaptureFacts) {
			f.Control = every(2*time.Second, 11*time.Second)
			f.KernelDrops = nil
		}, false, []string{"observation-requirement/capture-drops: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := good()
			tc.change(&f)
			ok, why := evidence.Assess(f).Complete(at(5*time.Second), at(10*time.Second))
			if ok != tc.ok || len(why) != len(tc.reasons) {
				t.Fatalf("got %v %q, want %v and reasons %q", ok, why, tc.ok, tc.reasons)
			}
			for i, r := range tc.reasons {
				if !strings.HasPrefix(why[i], r) {
					t.Errorf("reason %q, want %q", why[i], r)
				}
			}
		})
	}

	// An interval that ends before the BYE ends the pause there too.
	f := good()
	f.Control = append(every(2*time.Second, 7950*time.Millisecond), every(8100*time.Millisecond, 11*time.Second)...)
	if ok, why := evidence.Assess(f).Complete(at(5*time.Second), at(8*time.Second)); !ok {
		t.Errorf("a pause 50 ms before the end of [5 s, 8 s]: got %q", why)
	}
}
