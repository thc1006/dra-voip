//go:build linux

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

package node

import (
	"os"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// drained returns an epoch whose first registration in Kamailio had token,
// "" for none, and whose relay ended after its drain report: its block is
// Cleaning.
func (tn *testNode) drained(t *testing.T, token string) ids.EpochID {
	t.Helper()
	alive := true
	epoch := tn.serving(t, &alive)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.RegisteredToken = token; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := tn.reportDrainComplete(os.Getpid(), epoch, testReport); r.Result != authority.OK {
		t.Fatalf("drain report: %+v", r)
	}
	alive, tn.dumps = false, nil
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("relay ended: %v, block %s", err, tn.block(t).State)
	}
	return epoch
}

// evidenceRound runs SyncEpochStatus with the executor's answer ev, unless
// nil, and returns the request then.
func (tn *testNode) evidenceRound(t *testing.T, epoch ids.EpochID, ev *v1alpha1.CleaningEvidence) string {
	t.Helper()
	name := tn.recorded(t, epoch)
	if ev != nil {
		tn.res.mu.Lock()
		tn.res.objs[name].Status.Kamailio.Evidence = *ev
		tn.res.mu.Unlock()
	}
	if err := tn.SyncEpochStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	re, err := tn.res.Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return re.Status.Node.EvidenceRequest
}

func (tn *testNode) cleaned(t *testing.T) string {
	t.Helper()
	if err := tn.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	return tn.block(t).State
}

// A Cleaning block of an epoch registered in Kamailio waits for an answer
// to the node's request that holds; one that does not is asked for again
// evidenceRetry after it was made (design L736 to L739).
func TestCleaningEvidence(t *testing.T) {
	tn := newTestNode(t)
	boot := int64(42)
	tn.Boottime = func() int64 { return boot }
	epoch := tn.drained(t, "t1")
	if req := tn.evidenceRound(t, epoch, nil); tn.cleaned(t) != "Cleaning" {
		t.Fatalf("Cooling before an answer to %q", req)
	}
	for _, c := range []struct {
		name   string
		change func(*v1alpha1.CleaningEvidence)
	}{
		{"another token", func(ev *v1alpha1.CleaningEvidence) { ev.FirstToken = "t2" }},
		{"token changed", func(ev *v1alpha1.CleaningEvidence) { ev.TokenStable = false }},
		{"a candidate", func(ev *v1alpha1.CleaningEvidence) { ev.OutOfCandidates = false }},
		{"a profile", func(ev *v1alpha1.CleaningEvidence) { ev.Profiles = 1 }},
		{"a call without evidence", func(ev *v1alpha1.CleaningEvidence) { ev.Unterminated = 1 }},
		{"time left", func(ev *v1alpha1.CleaningEvidence) { ev.RemainingWaitMillis = 1 }},
		// Unanswered, the request stands.
		{"another nonce", func(ev *v1alpha1.CleaningEvidence) { ev.Nonce = strings.Repeat("0", 32) }},
	} {
		req := tn.evidenceRound(t, epoch, nil)
		ev := v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true}
		c.change(&ev)
		if again := tn.evidenceRound(t, epoch, &ev); again != req || tn.cleaned(t) != "Cleaning" {
			t.Fatalf("%s: request %q to %q, block %s; want the same, Cleaning", c.name, req, again, tn.block(t).State)
		}
		boot += int64(evidenceRetry)
		if next := tn.evidenceRound(t, epoch, nil); (next == req) != (c.name == "another nonce") {
			t.Errorf("%s: request %q after %v, then %q", c.name, req, evidenceRetry, next)
		}
	}
	// A packet in the time rule's wait comes before the quiet window.
	tn.Media = media(1)
	req := tn.evidenceRound(t, epoch, nil)
	tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true})
	if got := tn.cleaned(t); got != "Cleaning" {
		t.Fatalf("block %s once the answer held, want Cleaning for the quiet window", got)
	}
	boot += int64(QuietWindow)
	if got := tn.cleaned(t); got != "Cooling" || !strings.Contains(tn.log.String(), req) {
		t.Errorf("block %s, nonce %s in the event log %v; want Cooling, true", got, req, strings.Contains(tn.log.String(), req))
	}
}

// An epoch never registered in Kamailio gets no request and needs no answer.
func TestCleaningWithoutRegistration(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.drained(t, "")
	req := tn.evidenceRound(t, epoch, nil)
	if got := tn.cleaned(t); got != "Cleaning" {
		t.Fatalf("block %s at the first read, want Cleaning for the quiet window", got)
	}
	tn.Boottime = func() int64 { return 42 + int64(QuietWindow) }
	if got := tn.cleaned(t); req != "" || got != "Cooling" {
		t.Errorf("request %q, block %s after the quiet window; want none, Cooling", req, got)
	}
}

// The quiet window starts when the node takes in the answer that holds: a
// packet after it quarantines the block at the next round, and also after
// a restart of the node, which asks again (design L742).
func TestCleaningQuietWindowFromAnswer(t *testing.T) {
	for _, restart := range []bool{false, true} {
		tn := newTestNode(t)
		epoch := tn.drained(t, "t1")
		answer := func() {
			req := tn.evidenceRound(t, epoch, nil)
			tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true})
		}
		tn.Media = media(5)
		answer()
		tn.Media = media(6)
		if restart {
			tn.asks = nil
			answer()
		}
		if got := tn.cleaned(t); got != "Quarantined" || tn.reason(t) != "CleaningEvidenceConflict" {
			t.Errorf("restart %v: block %s for %q, want Quarantined for CleaningEvidenceConflict", restart, got, tn.reason(t))
		}
	}
}

// An answer to the request that must not be used quarantines the block at
// once, with or without the token, and never holds; one to another request
// does not.
func TestCleaningDistrusted(t *testing.T) {
	for _, token := range []string{"", "t1"} {
		tn := newTestNode(t)
		epoch := tn.drained(t, "t1")
		req := tn.evidenceRound(t, epoch, nil)
		tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: strings.Repeat("0", 32), Untrusted: true})
		if b := tn.block(t); b.State != "Cleaning" {
			t.Fatalf("block %s after an answer to another request", b.State)
		}
		tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, Untrusted: true, FirstToken: token, TokenStable: true, OutOfCandidates: true})
		if ask, _ := tn.evidence(epoch); ask.held {
			t.Errorf("token %q: an untrusted answer held", token)
		}
		if b := tn.block(t); b.State != "Quarantined" || len(tn.bqs.objs) != 1 {
			t.Fatalf("token %q: block %s, %d BlockQuarantines; want Quarantined, 1", token, b.State, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != "KamailioDistrusted" || s.BlockState != "Cleaning" {
				t.Errorf("token %q: reason %s from %s, want KamailioDistrusted from Cleaning", token, s.Reason, s.BlockState)
			}
		}
	}
}
