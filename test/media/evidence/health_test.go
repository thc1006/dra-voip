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
	check(t, func(*evidence.CaptureFacts) {}, "capture-drops", dropsOK, true)
}
