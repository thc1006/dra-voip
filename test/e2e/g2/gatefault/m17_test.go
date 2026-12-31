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
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// replaced returns a run of M17's replaced variant that passes: NG05's
// passing run, held after the journal's Request, with a listener on
// RTPengine's port from 1150 ms.
func replaced() Replaced {
	k := killed()
	k.Point = "gate/offer-before-exchange"
	k.Hold = []HoldEvent{{t0, "hit gate/offer-before-exchange"}, {ms(1000), "killed 4242"}, {ms(1100), "gone 4242"},
		{ms(1120), "squat"}, {ms(1150), "listening"}, {ms(1199), "released gate/offer-before-exchange"}}
	return Replaced{
		Killed:   k,
		Squatter: "999",
		Listing:  "LISTEN 0 16 127.0.0.1:2223 0.0.0.0:* users:((\"perl\",pid=999,fd=3))\n",
	}
}

func m17(r Replaced) []g1.Observation {
	r.Hit = hitFirst(r.Hit, r.Journal, r.JournalCut, r.Call)
	return r.rows()
}

func TestM17(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, reason string
		mod                   func(r *Replaced)
	}{
		{"replaced", "PASS", "", func(*Replaced) {}},
		{"listening after the release", "INVALID", "in that order", func(r *Replaced) { r.Hold[4].At = ms(1300) }},
		{"listening before RTPengine was gone", "INVALID", "in that order", func(r *Replaced) { r.Hold[4].At = ms(1050) }},
		{"no listening line", "INVALID", "no listening line", func(r *Replaced) { r.Squatter = "" }},
		{"another pid listens", "INVALID", "pid 999", func(r *Replaced) { r.Listing = strings.ReplaceAll(r.Listing, "999", "998") }},
		{"another port", "INVALID", "port 2223", func(r *Replaced) { r.Listing = strings.ReplaceAll(r.Listing, "2223", "2224") }},
		{"connected, not listening", "INVALID", "no LISTEN line", func(r *Replaced) {
			r.Listing = "ESTAB 0 0 127.0.0.1:2223 127.0.0.1:2299 users:((\"perl\",pid=999,fd=3))\n"
		}},
		{"helper timed out", "INVALID", "timed out", func(r *Replaced) { r.Hold[4].What = "timeout listening" }},
		{"nothing written", "INVALID", "wrote nothing", func(r *Replaced) { r.Segments[3].Payload = nil }},
		{"gate sequence past 2^31", "PASS", "", func(r *Replaced) { pastHalf(&r.Killed) }},
		{"accepted", "FAIL", "got a connection", func(r *Replaced) {
			r.Accepts = append(r.Accepts, "accept 1797740502 127.0.0.1:40001 0")
		}},
		{"reconnected", "FAIL", "a SYN from", func(r *Replaced) {
			r.Segments[4].SYN, r.Segments[4].Src, r.Segments[4].Dst = true, r.Segments[4].Dst, r.Segments[4].Src
		}},
		{"X unknown", "INVALID", unknownX, func(r *Replaced) { r.Call = "" }},
		{"X unknown, no termination record", "FAIL", "does not end with", func(r *Replaced) { r.Call, r.Journal = "", r.Journal[:3] }},
		{"reply journaled", "FAIL", "does not end with", func(r *Replaced) { r.Journal[1].Kind = journal.Reply }},
		{"no Unknown", "FAIL", "does not end with", func(r *Replaced) { r.Journal[1].Kind = journal.Request }},
		{"not ended", "FAIL", "does not end with", func(r *Replaced) { r.Journal = r.Journal[:3] }},
		{"another call", "FAIL", "does not end with", func(r *Replaced) { r.Journal[2].CallID = "x2" }},
		{"journal cut", "INVALID", "journal cut", func(r *Replaced) { r.Journal, r.JournalCut = r.Journal[:3], errJournalCut }},
		{"reply journaled, journal cut", "INVALID", "may have hit an offer after the first of call x1", func(r *Replaced) {
			r.Journal[1].Kind, r.Journal, r.JournalCut = journal.Reply, r.Journal[:2], errJournalCut
		}},
		{"another call, journal cut after its end", "FAIL", "does not end with", func(r *Replaced) { r.Journal[2].CallID, r.JournalCut = "x2", errJournalCut }},
		{"container running", "FAIL", "did not end", func(r *Replaced) { r.Relay.State.Terminated = nil }},
		{"second RTPengine", "FAIL", "2 rtpengine started", func(r *Replaced) { r.Started = 2 }},
		{"no RTPengine start in the log", "INVALID", "no rtpengine started line", func(r *Replaced) { r.Started = 0 }},
		{"R's log cut", "INVALID", "relay-R.log: the log ends", func(r *Replaced) { r.Cut = g1.LogCut([]byte("time=x")) }},
		{"second RTPengine in a log cut", "FAIL", "2 rtpengine started", func(r *Replaced) { r.Started, r.Cut = 2, g1.LogCut([]byte("time=x")) }},
		{"no quarantine", "FAIL", "no BlockQuarantine", func(r *Replaced) { r.Quarantines = nil }},
		{"released without the kill", "INVALID", "killed false", func(r *Replaced) { r.unkilled() }},
		{"hold.log cut after the hit, R runs on", "INVALID", "killed false", func(r *Replaced) { r.unkilled(); r.Hold = r.Hold[:1] }},
		{"no hit", "INVALID", "fault-hits.log has []", func(r *Replaced) { r.control() }},
		{"no hit, block given out", "FAIL", "claim relay-4-claim got b1", func(r *Replaced) { r.control(); r.given() }},
		{"no hit, R runs on", "FAIL", "does not end with", func(r *Replaced) {
			r.control()
			r.Journal, r.Relay.State = r.Journal[:2], corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
		}},
		{"no hit, container running", "FAIL", "R's relay container did not end", func(r *Replaced) { r.control(); r.Relay.State.Terminated = nil }},
		// Without the kill R may run on.
		{"no hit, no kill", "INVALID", "nothing shows the fault", func(r *Replaced) {
			r.control()
			r.Hold, r.Journal, r.Relay.State.Terminated, r.Quarantines = nil, r.Journal[:2], nil, nil
		}},
		{"no hits file, no Unknown", "FAIL", "does not end with", func(r *Replaced) { r.Hit, r.Journal[1].Kind = noHit(), journal.Request }},
		{"no hits file, reply journaled", "FAIL", "Reply for x1", func(r *Replaced) { r.Hit, r.Journal[1].Kind = noHit(), journal.Reply }},
		{"no hits file, reply journaled, journal cut", "INVALID", "nothing shows the fault", func(r *Replaced) {
			r.Hit, r.Journal[1].Kind, r.Journal, r.JournalCut = noHit(), journal.Reply, r.Journal[:2], errJournalCut
		}},
		{"no hits file, journal cut, block given out", "FAIL", "claim relay-4-claim got b1", func(r *Replaced) {
			r.Hit, r.Journal, r.JournalCut = noHit(), r.Journal[:2], errJournalCut
			r.given()
		}},
		{"no hit, second RTPengine", "FAIL", "2 rtpengine started", func(r *Replaced) { r.Hit, r.Started = noHit(), 2 }},
		{"no hit, accepted", "FAIL", "got a connection", func(r *Replaced) { r.Hit, r.Accepts = noHit(), []string{"accept 1797740502 127.0.0.1:40001 0"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := replaced()
			tc.mod(&r)
			v, reasons := verdict(m17(r)...)
			if v != tc.verdict || tc.reason != "" && !strings.Contains(strings.Join(reasons, "\n"), tc.reason) {
				t.Errorf("verdict %s %q, want %s with %q", v, reasons, tc.verdict, tc.reason)
			}
			if got := fmt.Sprint(M17Ends(r).Reasons); r.Cut != nil && !strings.Contains(got, "relay-R.log: the log ends") {
				t.Errorf("M17Ends() = %s, want why the log is not whole", got)
			}
		})
	}
}

// squatter.log as workerdrv.sh's hold writes it in listen mode.
func TestReadSquatter(t *testing.T) {
	pid, accepts, err := readSquatter(write(t, "squatter.log", "# pid 4170 912334\nlisten 4171\naccept 1797740502 127.0.0.1:40001 3\n"), "listen")
	if err != nil || pid != "4171" || !slices.Equal(accepts, []string{"accept 1797740502 127.0.0.1:40001 3"}) {
		t.Errorf("readSquatter = %q, %q, %v; want 4171 and one accept", pid, accepts, err)
	}
	if _, _, err := readSquatter(write(t, "bound.log", "# pid 4170 912334\nbound 4171\n"), "listen"); err == nil {
		t.Error("readSquatter read a bound holder's log")
	}
	if pid, _, err := readSquatter(write(t, "connected.log", "# pid 4170 912334\nconnected 4171\n"), "connected"); err != nil || pid != "4171" {
		t.Errorf("readSquatter of a connected holder = %q, %v; want 4171", pid, err)
	}
}

// A kind run of M17's replaced variant that passed: every observation
// holds from its files, but gatefault-image, which the test binary voids.
func TestM17KindRun(t *testing.T) {
	obs, err := M17(kindRun(t, "m17"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gatefault-hits holds", "m17v2-held holds", "m17v2-replaced holds", "m17v2-written holds",
		"m17v2-no-stale holds", "m17v2-no-accept holds", "m17v2-ends holds", "m17v2-quarantined holds", "gatefault-image void",
		"gatefault-leak holds", "gatefault-pod holds"}
	if got := kinds(obs); !slices.Equal(got, want) {
		t.Errorf("observations %q, want %q", got, want)
	}
}
