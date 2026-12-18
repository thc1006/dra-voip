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

package gatefault

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// lost returns an M16 run that passes.
func lost() Lost {
	return Lost{
		Hits: []string{"gate/offer-reply-lost drop"},
		Call: "x1",
		Backend: []ngstream.Direction{
			{Messages: []ngstream.Message{{At: t0, Cookie: "e-1", Value: map[string]any{"command": "offer", "call-id": "x1"}}}},
			{Messages: []ngstream.Message{{At: t0.Add(time.Millisecond), Cookie: "e-1", Value: map[string]any{"result": "ok"}}}},
		},
		Journal: []journal.Record{{Seq: 1, Kind: journal.Request, CallID: "x1"}, {Seq: 2, Kind: journal.Unknown, CallID: "x1"},
			{Seq: 3, Kind: journal.TombstoneSet, CallID: "x1"},
			{Seq: 4, Kind: journal.Terminated, Result: "gate: NG backend: read tcp 127.0.0.1:40000->127.0.0.1:2223: i/o timeout"}},
		Relay: corev1.ContainerStatus{Name: "relay", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(t0.Add(3 * time.Second))}}},
	}
}

// verdict returns the verdict of obs, as g1 sets it, and its reasons.
func verdict(obs ...g1.Observation) (string, []string) {
	r := g1.VariantRun{Observations: obs}
	r.Judge()
	var reasons []string
	for _, n := range r.Verdict.Reasons {
		reasons = append(reasons, string(n))
	}
	return string(r.Verdict.Value), reasons
}

func m16(l Lost) []g1.Observation {
	return []g1.Observation{precondition(l.Hits, "gate/offer-reply-lost drop"), M16Ended(l), M16Journal(l)}
}

func TestM16(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, reason string
		mod                   func(l *Lost)
	}{
		{"lost reply", "PASS", "", func(*Lost) {}},
		{"no reply", "INVALID", "no reply of RTPengine", func(l *Lost) { l.Backend = l.Backend[:1] }},
		{"reply not ok", "INVALID", "not ok", func(l *Lost) { l.Backend[1].Messages[0].Value["result"] = "error" }},
		{"other cause", "INVALID", "not its backend deadline", func(l *Lost) { l.Journal[3].Result = "rtpengine exited: signal: killed" }},
		{"gate did not end", "FAIL", "did not end", func(l *Lost) { l.Journal, l.Relay.State.Terminated = l.Journal[:3], nil }},
		{"ended late", "FAIL", "more than 6s after", func(l *Lost) { l.Relay.State.Terminated.FinishedAt = metav1.NewTime(t0.Add(7 * time.Second)) }},
		{"no unknown", "FAIL", "Unknown for x1: false", func(l *Lost) { l.Journal[1].Kind = journal.NotSent }},
		{"reply journaled", "FAIL", "Reply for x1: true", func(l *Lost) { l.Journal[1].Kind = journal.Reply }},
		{"tombstone cleared", "FAIL", "TombstoneClear for x1: true", func(l *Lost) { l.Journal[2].Kind = journal.TombstoneClear }},
		{"record after termination", "FAIL", "follows the termination", func(l *Lost) {
			l.Journal = append(l.Journal, journal.Record{Seq: 5, Kind: journal.Request, CallID: "x2"})
		}},
		// The control: the reply came, so the gate went on; only the
		// precondition decides.
		{"no hit", "INVALID", "fault-hits.log has []", func(l *Lost) {
			l.Hits, l.Journal, l.Relay.State.Terminated = nil, l.Journal[:1], nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := lost()
			tc.mod(&l)
			v, reasons := verdict(m16(l)...)
			if v != tc.verdict || tc.reason != "" && (len(reasons) == 0 || !strings.Contains(strings.Join(reasons, "\n"), tc.reason)) {
				t.Errorf("verdict %s %q, want %s with %q", v, reasons, tc.verdict, tc.reason)
			}
			if tc.name == "no hit" && len(reasons) != 1 {
				t.Errorf("reasons %q, want the precondition's alone", reasons)
			}
		})
	}
}
