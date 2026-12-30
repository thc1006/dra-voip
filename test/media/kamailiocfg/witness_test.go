//go:build g0a && linux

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

package kamailiocfg_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// records is the EndpointOwnership API of TestG2Witness.
type records []v1alpha1.EndpointOwnership

func (l records) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return &v1alpha1.EndpointOwnershipList{Items: slices.Clone(l)}, nil
}

func (l records) UpdateStatus(_ context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	for i := range l {
		if l[i].Name == eo.Name {
			l[i].Status = eo.Status
		}
	}
	return eo, nil
}

// TestG2Witness reads witnesses of a call that the executor's set admits,
// with the set, its relay's IP address, the Claim UID, the epoch and the
// revision drawn from the seed: while the set is a candidate, with a
// snapshot of its dialogs, once it left the candidates, once the call
// ended, and once its media has. Before the last, the executor answers
// requests for the cleaning evidence of the epoch, with the set's member
// enabled and disabled.
func TestG2Witness(t *testing.T) {
	s := *seed
	if s == 0 {
		s = rand.Uint64N(1 << 53)
	}
	t.Logf("seed %d", s)
	r := rand.New(rand.NewPCG(s, 1))
	id := 2 + r.Int32N(1<<20)
	b := newSeedBackend(t, r, false)
	sas := authorities{drawSet(r, id, b.addr)}
	want := sas[0].Spec
	t.Logf("set %d: relay %s, Claim UID %s, epoch %s", id, b.addr, want.ClaimUID, want.Epoch)
	k := startG2(t, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (%d, 'udp:%s');\n", id, b.addr))
	recs, res := owned(b.ip, sas), registrable(sas...)
	e := k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: res, EndpointOwnerships: recs, Warn: event, Note: event})

	callee := newUA(t, "callee", answerSDP)
	k.dialFrom(newUA(t, "", ""), "witness", callee).ack()
	callee.next(t, "ACK")
	// Kamailio does not restart, so every witness has this token.
	tok := rpcStructs(k.kamcmd("htable.get", "tok", "s:token"))
	if len(tok) != 1 || tok[0]["value"] == "" {
		t.Fatalf("tok token: %v, want a value", tok)
	}
	token := tok[0]["value"]
	ask := func(when string) (string, v1alpha1.Witness) {
		t.Helper()
		nonce := fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64())
		recs[0].Status.WitnessRequest = v1alpha1.WitnessRequest{Nonce: nonce, SetIDs: []int32{id}}
		if err := e.Witness(t.Context(), "eo-a"); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		return nonce, recs[0].Status.Witness
	}
	witness := func(when string, closed []int32, counts ...v1alpha1.WitnessCount) {
		t.Helper()
		nonce, w := ask(when)
		if w.Nonce != nonce || w.Source != "kamailio" || w.KamailioToken != token || w.CounterFault || w.Unattributed != 0 ||
			!slices.Equal(w.ClosedSetIDs, closed) || !slices.Equal(w.Counts, counts) {
			t.Errorf("%s: witness %+v; want token %s, sets %v closed and counts %+v", when, w, token, closed, counts)
		}
	}
	row := v1alpha1.WitnessCount{SetID: id, ClaimUID: want.ClaimUID, Epoch: want.Epoch, Dialogs: 1, Established: 1, TerminalOutstanding: 1}
	witness("a candidate", nil, row)
	res[0].Status.Kamailio.Registered = true
	if err := e.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := res[0].Status.Kamailio; st.Dialogs != 1 || st.SnapshotTime == "" {
		t.Errorf("snapshot %+v, want 1 dialog and its time", st)
	}

	sas[0].Spec.Candidate = false
	sas[0].Spec.Revision++
	if err := e.Apply(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	// Kamailio writes evt's now for the first time a second after its start.
	if !eventually(func() bool { _, err := k.call("htable.get", "evt", "s:now"); return err == nil }) {
		t.Fatal("evt has no now")
	}
	witness("out of the candidates", []int32{id}, row)

	ending := time.Now()
	k.kamcmd("dlg.terminate_dlg", "s:witness", "s:f-witness", "s:callee")
	k.settled("witness")
	// The callee may send media for 5 s more.
	witness("after the call", nil)

	nonce := strings.Repeat("c", 32)
	res[0].Status.Node.EvidenceRequest, res[0].Status.Kamailio.Token = nonce, token
	if err := e.Evidence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ev := res[0].Status.Kamailio.Evidence; ev.Nonce != nonce || ev.OutOfCandidates {
		t.Errorf("evidence %+v with the member enabled, want an answer not out of the candidates", ev)
	}
	sas[0].Spec.Available = false
	sas[0].Spec.Revision++
	if err := errors.Join(e.Apply(t.Context(), id), e.Reenable(t.Context(), sas)); err != nil {
		t.Fatal(err)
	}
	nonce = strings.Repeat("d", 32)
	res[0].Status.Node.EvidenceRequest = nonce
	if err := e.Evidence(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The wait is 5 s from the last reply to a BYE, whose time is rounded up
	// to a second: at least 5 s less the time since the call was ended. At
	// most it is 1 s more for that time, 1 s for evt's now, and 3 s for a
	// busy host.
	least := (5*time.Second - time.Since(ending)).Milliseconds()
	ev := res[0].Status.Kamailio.Evidence
	left := ev.RemainingWaitMillis
	ev.ReadTime, ev.RemainingWaitMillis = "", 0
	if want := (v1alpha1.CleaningEvidence{Nonce: nonce, FirstToken: token, TokenStable: true, OutOfCandidates: true}); ev != want || left < least || left > 10000 {
		t.Errorf("evidence %+v with %d ms left, want %+v and %d to 10000 ms", ev, left, want, least)
	}
	if !eventually(func() bool { _, w := ask("after the media"); return slices.Equal(w.ClosedSetIDs, []int32{id}) }) {
		t.Errorf("after the media: witness %+v, want set %d closed", recs[0].Status.Witness, id)
	}
}
