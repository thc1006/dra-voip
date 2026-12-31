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
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// squatted returns a run of M17's before-child variant that passes: a
// socket of pid 999 on port 2223 from 40 ms after the hit, and the end of
// R, of epoch e1, with the termination that names it.
func squatted() Squatted {
	return Squatted{
		Hold:     []HoldEvent{{t0, "hit relay/before-child"}, {ms(40), "squatting"}, {ms(41), "released relay/before-child"}},
		Port:     2223,
		Squatter: "999",
		Listing:  "ESTAB 0 0 127.0.0.1:2223 127.0.0.1:2299 users:((\"perl\",pid=999,fd=3))\n",
		Epoch:    "e1",
		Journal:  []journal.Record{{Seq: 1, Kind: journal.Terminated, Result: "socket 127.0.0.1:2223 of relayBackend is not rtpengine's"}},
		Kept:     lost().Kept,
	}
}

func epochReady(epoch string) events.Event {
	return events.Event{Seq: 8, Kind: "epoch-ready", Data: []byte(`{"block":"b1","epoch":"` + epoch + `"}`)}
}

func m17bc(s Squatted) []g1.Observation {
	return s.rows()
}

func TestM17BeforeChild(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, reason string
		mod                   func(s *Squatted)
	}{
		{"before-child", "PASS", "", func(*Squatted) {}},
		{"squatting after the release", "INVALID", "in that order", func(s *Squatted) { s.Hold[1].At = ms(50) }},
		{"no squatting line", "INVALID", "in that order", func(s *Squatted) { s.Hold = append(s.Hold[:1], s.Hold[2]) }},
		{"no hit line", "INVALID", "in that order", func(s *Squatted) { s.Hold = s.Hold[1:] }},
		{"no release line", "INVALID", "in that order", func(s *Squatted) { s.Hold = s.Hold[:2] }},
		{"squatting before the hit", "INVALID", "in that order", func(s *Squatted) { s.Hold[0].At, s.Hold[1].At = ms(40), t0 }},
		{"no connected line", "INVALID", "no connected line", func(s *Squatted) { s.Squatter = "" }},
		{"the squatter listens", "INVALID", "does not listen", func(s *Squatted) {
			s.Listing = strings.Replace(s.Listing, "ESTAB", "LISTEN", 1)
		}},
		{"another pid", "INVALID", "pid 999", func(s *Squatted) { s.Listing = strings.ReplaceAll(s.Listing, "999", "998") }},
		{"another port", "INVALID", "port 2223", func(s *Squatted) { s.Listing = strings.Replace(s.Listing, "2223", "2224", 1) }},
		{"helper timed out", "INVALID", "timed out", func(s *Squatted) { s.Hold[1].What = "timeout squatting" }},
		{"no socket of the squatter, and R serves", "INVALID", "nothing shows the fault", func(s *Squatted) {
			s.Hold[1].What, s.Squatter, s.Listing = "timeout squatting", "", ""
			s.Journal, s.Relay.State.Terminated, s.Quarantines = []journal.Record{{Kind: journal.Request, CallID: "x1"}}, nil, nil
			s.Events = append(s.Events, epochReady("e1"))
		}},
		{"another cause", "INVALID", "another cause", func(s *Squatted) { s.Journal[0].Result = "rtpengine exited: exit status 255" }},
		{"served a call", "FAIL", "of kind", func(s *Squatted) {
			s.Journal = append([]journal.Record{{Seq: 1, Kind: journal.Request, CallID: "x1"}}, s.Journal...)
		}},
		{"no termination", "FAIL", "no termination", func(s *Squatted) { s.Journal = nil }},
		{"journal cut", "INVALID", "journal cut", func(s *Squatted) { s.Journal, s.JournalCut = nil, errJournalCut }},
		{"served a call, journal cut", "FAIL", "of kind", func(s *Squatted) {
			s.Journal, s.JournalCut = []journal.Record{{Seq: 1, Kind: journal.Request, CallID: "x1"}}, errJournalCut
		}},
		{"the node's scan first", "INVALID", "scan found the squatter first", func(s *Squatted) {
			s.Journal, s.Quarantines[0].Spec.Reason = nil, "ForeignSocket"
			s.Events = append(s.Events, epochReady("e2"))
		}},
		{"the node's scan on another block", "FAIL", "no termination", func(s *Squatted) {
			s.Journal = nil
			s.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: s.Node, Block: "b2", Reason: "ForeignSocket"}}}
		}},
		{"the node's scan on another node", "FAIL", "no termination", func(s *Squatted) {
			s.Journal = nil
			s.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: "worker-b", Block: s.Block, Reason: "ForeignSocket"}}}
		}},
		{"the node's scan first, R's block unknown", "INVALID", "scan found the squatter first", func(s *Squatted) {
			s.Journal, s.Quarantines[0].Spec.Reason, s.Block = nil, "ForeignSocket", ""
		}},
		{"no termination, no list of BlockQuarantines", "INVALID", "scan may have found the squatter first", func(s *Squatted) {
			s.Journal, s.Quarantines, s.ListErr = nil, nil, errors.New("no list")
		}},
		{"no termination, ready to register, no list of BlockQuarantines", "FAIL", "no termination", func(s *Squatted) {
			s.Journal, s.Quarantines, s.ListErr = nil, nil, errors.New("no list")
			s.Events = append(s.Events, epochReady("e1"))
		}},
		{"termination, then the node's scan", "PASS", "", func(s *Squatted) { s.Quarantines[0].Spec.Reason = "ForeignSocket" }},
		{"checks passed", "FAIL", "passed its checks with the squatter on port 2223", func(s *Squatted) { s.Checked = true }},
		{"checks passed, then the node's scan", "FAIL", "passed its checks", func(s *Squatted) {
			s.Journal, s.Quarantines[0].Spec.Reason, s.Checked = nil, "ForeignSocket", true
		}},
		{"checks passed, the squatter listens", "INVALID", "does not listen", func(s *Squatted) {
			s.Listing, s.Checked = strings.Replace(s.Listing, "ESTAB", "LISTEN", 1), true
		}},
		{"ready to register", "FAIL", "e1 was ready to register", func(s *Squatted) { s.Events = append(s.Events, epochReady("e1")) }},
		{"ready to register, then the node's scan", "FAIL", "no termination", func(s *Squatted) {
			s.Journal, s.Quarantines[0].Spec.Reason = nil, "ForeignSocket"
			s.Events = append(s.Events, epochReady("e1"))
		}},
		{"container running", "FAIL", "did not end", func(s *Squatted) { s.Relay.State.Terminated = nil }},
		{"no quarantine", "FAIL", "no BlockQuarantine", func(s *Squatted) { s.Quarantines = nil }},
		// RTPengine has the port, and the squatter cannot bind it.
		{"control: no hit", "INVALID", "fault-hits.log has []", func(s *Squatted) {
			s.Hit, s.Squatter, s.Journal, s.Relay.State.Terminated, s.Quarantines = noHit(), "", []journal.Record{{Kind: journal.Request, CallID: "x1"}}, nil, nil
			s.Events = append(s.Events, epochReady("e1"))
		}},
		{"no hit, served a call", "FAIL", "of kind", func(s *Squatted) {
			s.Hit, s.Journal = noHit(), append([]journal.Record{{Seq: 1, Kind: journal.Request, CallID: "x1"}}, s.Journal...)
		}},
		{"no hit, no termination", "FAIL", "no termination", func(s *Squatted) { s.Hit, s.Journal = noHit(), nil }},
		{"no hit, ready to register", "FAIL", "e1 was ready to register", func(s *Squatted) { s.Hit, s.Events = noHit(), append(s.Events, epochReady("e1")) }},
		{"no hit, container running", "FAIL", "did not end", func(s *Squatted) { s.Hit, s.Relay.State.Terminated = noHit(), nil }},
		{"no hit, no termination, block given out", "FAIL", "claim relay-4-claim got b1", func(s *Squatted) {
			s.Hit, s.Journal = noHit(), nil
			s.given()
		}},
		{"no hit, journal cut, block given out", "FAIL", "claim relay-4-claim got b1", func(s *Squatted) {
			s.Hit, s.Journal, s.JournalCut = noHit(), nil, errJournalCut
			s.given()
		}},
		{"no hit, no squatter, block given out", "FAIL", "claim relay-4-claim got b1", func(s *Squatted) {
			s.Hit, s.Squatter, s.Listing = noHit(), "", ""
			s.given()
		}},
		{"no hit, ended before its start was confirmed", "INVALID", "nothing shows the fault", func(s *Squatted) {
			s.Hit, s.Squatter, s.Listing, s.Journal = noHit(), "", "", nil
			s.given()
		}},
		{"no hit, no squatter, journal cut", "INVALID", "nothing shows the fault", func(s *Squatted) {
			s.Hit, s.Squatter, s.Listing, s.Journal, s.JournalCut = noHit(), "", "", nil, errJournalCut
			s.given()
		}},
		{"no hit, checks passed", "FAIL", "passed its checks", func(s *Squatted) { s.Hit, s.Checked = noHit(), true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := squatted()
			tc.mod(&s)
			v, reasons := verdict(m17bc(s)...)
			if v != tc.verdict || tc.reason != "" && !strings.Contains(strings.Join(reasons, "\n"), tc.reason) {
				t.Errorf("verdict %s %q, want %s with %q", v, reasons, tc.verdict, tc.reason)
			}
		})
	}
}

// A kind run of M17's before-child variant that passed: every observation
// holds from its files, but gatefault-image, which the test binary voids.
// With R's epoch ready in the node's record, or RTPengine's checks passed
// in R's log, m17bc-refused fails; another line of R's does not fail it,
// and it is void if R's log was not read whole.
// Without relay-R.log, M17BeforeChild returns an error.
func TestM17BeforeChildKindRun(t *testing.T) {
	t.Parallel()
	const unread = `failed to open log file "/var/log/pods/x/0.log": open /var/log/pods/x/0.log: permission denied`
	ready := `dravoip-event {"seq":200,"kind":"epoch-ready","data":{"block":"ep-45576ed74e9996f55c5a222b","epoch":"184e15a46916c576cd38d58ec21a8544"}}` + "\n"
	checked := `time=2026-12-21T14:14:28.869Z level=INFO msg="rtpengine passed its checks" epoch=184e15a46916c576cd38d58ec21a8544` + "\n"
	for _, tc := range []struct {
		name, file, line, refused string
	}{
		{"as run", "node.log", "", "m17bc-refused holds"},
		{"R's epoch ready", "node.log", ready, "m17bc-refused fail"},
		{"R's checks passed", "relay-R.log", checked, "m17bc-refused fail"},
		{"another epoch's checks passed", "relay-R.log", strings.Replace(checked, "184e", "284e", 1), "m17bc-refused holds"},
		{"kubelet's error after R's log", "relay-R.log", unread, "m17bc-refused void"},
		{"R's checks passed before kubelet's error", "relay-R.log", checked + unread, "m17bc-refused fail"},
		{"R's other line", "relay-R.log", strings.Replace(checked, "rtpengine passed its checks", "drained before ConfirmStart", 1), "m17bc-refused holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := kindRun(t, "m17bc")
			f, err := os.OpenFile(filepath.Join(dir, tc.file), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(tc.line)
			if err := errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
			obs, err := M17BeforeChild(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"gatefault-hits holds", "m17bc-squatter holds", tc.refused, "m17bc-quarantined holds",
				"gatefault-image void", "gatefault-leak holds", "gatefault-pod holds"}
			if got := kinds(obs); !slices.Equal(got, want) {
				t.Errorf("observations %q, want %q", got, want)
			}
		})
	}
	dir := kindRun(t, "m17bc")
	if err := os.Remove(filepath.Join(dir, "relay-R.log")); err != nil {
		t.Fatal(err)
	}
	if _, err := M17BeforeChild(dir); err == nil {
		t.Error("M17BeforeChild without relay-R.log: no error")
	}
}

// A cut r-epoch voids m17bc-refused, and is an error beside the rows. R's
// log has no other relay's lines, so checks that passed still fail the run.
func TestM17BeforeChildCutEpoch(t *testing.T) {
	dir := kindRun(t, "m17bc")
	want := []string{"gatefault-hits holds", "m17bc-squatter holds", "m17bc-refused void", "m17bc-quarantined holds",
		"gatefault-image void", "gatefault-leak holds", "gatefault-pod holds"}
	epoch := filepath.Join(dir, "r-epoch")
	for _, text := range []string{"184e15a46916c576cd38d58ec21a8544", "184e15a46916c576cd38d58ec21a854", ""} {
		if err := os.WriteFile(epoch, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		obs, err := M17BeforeChild(dir)
		if got := kinds(obs); !slices.Equal(got, want) || err == nil || !strings.Contains(err.Error(), "r-epoch is cut") {
			t.Errorf("r-epoch %q: %q, %v; want %q and an error that it is cut", text, got, err, want)
		}
	}
	rewrite(t, filepath.Join(dir, "relay-R.log"), "\nvoip-relay run: ", "\n"+
		`time=2026-12-21T14:14:28.869Z level=INFO msg="rtpengine passed its checks" epoch=184e15a46916c576cd38d58ec21a8544`+"\nvoip-relay run: ")
	if obs, _ := M17BeforeChild(dir); !slices.Contains(kinds(obs), "m17bc-refused fail") {
		t.Errorf("r-epoch cut and checks passed: %q, want m17bc-refused fail", kinds(obs))
	}
}

// A node log that was not read whole voids what the run needs it not to
// show. What it shows still fails the run.
func TestM17BeforeChildNodeLogCut(t *testing.T) {
	t.Parallel()
	const (
		unread  = `failed to read log file "0.log": input/output error`
		ready   = `dravoip-event {"seq":200,"kind":"epoch-ready","data":{"block":"ep-45576ed74e9996f55c5a222b","epoch":"184e15a46916c576cd38d58ec21a8544"}}` + "\n"
		cleaned = `dravoip-event {"seq":200,"kind":"block-state","data":{"block":"ep-45576ed74e9996f55c5a222b","from":"Quarantined","to":"Cleaning"}}` + "\n"
	)
	for _, tc := range []struct {
		name, tail           string
		empty                bool
		refused, quarantined string
	}{
		{"empty", "", true, "void", "void"},
		{"no event", "INFO self check\n", true, "void", "void"},
		{"kubelet's error alone", unread, true, "void", "void"},
		{"kubelet's error after the log", unread, false, "void", "void"},
		{"an event cut", ready[:60], false, "void", "void"},
		{"an event cut by kubelet's error", ready[:60] + unread + "\n", false, "void", "void"},
		{"R's epoch ready", ready + unread, false, "fail", "void"},
		{"the block cleaned", cleaned + ready[:60], false, "void", "fail"},
		{"the block cleaned and the next event cut by kubelet's error", cleaned + ready[:60] + unread + "\n", false, "void", "fail"},
		{"the block cleaned after kubelet's error", unread + "\n" + cleaned, false, "void", "fail"},
		{"the block cleaned, without the newline", strings.TrimSuffix(cleaned, "\n"), false, "void", "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := kindRun(t, "m17bc")
			name := filepath.Join(dir, "node.log")
			b, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if tc.empty {
				b = nil
			}
			if err := os.WriteFile(name, append(b, tc.tail...), 0o644); err != nil {
				t.Fatal(err)
			}
			obs, err := M17BeforeChild(dir)
			if err != nil {
				t.Fatal(err)
			}
			got := kinds(obs)
			for _, want := range []string{"m17bc-refused " + tc.refused, "m17bc-quarantined " + tc.quarantined} {
				if !slices.Contains(got, want) {
					t.Errorf("observations %q, want %q among them", got, want)
				}
			}
		})
	}
}

// A node log whose first event has no time may start after R's Pod was made.
func TestM17BeforeChildNodeNoTime(t *testing.T) {
	dir := kindRun(t, "m17bc")
	rewrite(t, filepath.Join(dir, "node.log"), `"realtime":1797862385082631870,`, "")
	obs, err := M17BeforeChild(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"m17bc-refused void", "m17bc-quarantined void"} {
		if got := kinds(obs); !slices.Contains(got, want) {
			t.Errorf("observations %q, want %q among them", got, want)
		}
	}
}

// A node log that starts after R's Pod was made, as after a restart of
// dra-voip-node, voids what the run needs it not to show. What it shows
// still fails the run.
func TestM17BeforeChildNodeStart(t *testing.T) {
	const ready = `dravoip-event {"seq":200,"kind":"epoch-ready","data":{"epoch":"184e15a46916c576cd38d58ec21a8544"}}` + "\n"
	for _, tc := range []struct{ created, tail, refused, quarantined string }{
		{"2026-12-21T14:13:06Z", "", "holds", "holds"},
		{"2026-12-21T14:13:05Z", "", "void", "void"}, // event 1 is 83 ms later
		{"2026-12-21T14:13:05Z", ready, "fail", "void"},
	} {
		dir := kindRun(t, "m17bc")
		name := filepath.Join(dir, "relay-pod.json")
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		b = bytes.Replace(b, []byte(`"creationTimestamp": "2026-12-21T14:14:17Z"`), []byte(`"creationTimestamp": "`+tc.created+`"`), 1)
		log, err := os.OpenFile(filepath.Join(dir, "node.log"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, werr := log.WriteString(tc.tail)
		if err := errors.Join(os.WriteFile(name, b, 0o644), werr, log.Close()); err != nil {
			t.Fatal(err)
		}
		obs, err := M17BeforeChild(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := kinds(obs)
		for _, want := range []string{"m17bc-refused " + tc.refused, "m17bc-quarantined " + tc.quarantined} {
			if !slices.Contains(got, want) {
				t.Errorf("R's Pod made at %s, log and %q: observations %q, want %q among them", tc.created, tc.tail, got, want)
			}
		}
	}
}
