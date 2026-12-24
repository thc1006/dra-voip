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
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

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
// revision drawn from the seed: while the set is a candidate, once it
// left the candidates, and once the call ended.
func TestG2Witness(t *testing.T) {
	s := *seed
	if s == 0 {
		s = rand.Uint64N(1 << 53)
	}
	t.Logf("seed %d", s)
	r := rand.New(rand.NewPCG(s, 1))
	id := 2 + r.Int32N(1<<20)
	b := newSeedBackend(t, r, false)
	sas := authorities{{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("set-%d", id)}, Spec: v1alpha1.SetAuthoritySpec{
		SetID: id, Member: "udp:" + b.addr, Revision: 2 + r.Int64N(1000), Term: 1, Registered: true, Available: true, Candidate: true,
		ClaimUID: fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", r.Uint32(), r.IntN(1<<16), r.IntN(1<<16), r.IntN(1<<16), r.Uint64N(1<<48)),
		Epoch:    fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64())}}}
	want := sas[0].Spec
	t.Logf("set %d: relay %s, Claim UID %s, epoch %s", id, b.addr, want.ClaimUID, want.Epoch)
	k := startG2(t, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (%d, 'udp:%s');\n", id, b.addr))
	recs := records{{ObjectMeta: metav1.ObjectMeta{Name: "eo-a"}, Spec: v1alpha1.EndpointOwnershipSpec{LocalIP: b.ip,
		Blocks: []v1alpha1.BlockEntry{{Name: "b0", KamailioSetID: id}}}}}
	e := k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: registrable(sas), EndpointOwnerships: recs, Warn: event, Note: event})

	callee := newUA(t, "callee", answerSDP)
	k.dialFrom(newUA(t, "", ""), "witness", callee).ack()
	callee.next(t, "ACK")
	witness := func(when string, closed []int32, counts ...v1alpha1.WitnessCount) {
		t.Helper()
		nonce := fmt.Sprintf("%032x", r.Uint64())
		recs[0].Status.WitnessRequest = v1alpha1.WitnessRequest{Nonce: nonce, SetIDs: []int32{id}}
		if err := e.Witness(t.Context(), "eo-a"); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		w := recs[0].Status.Witness
		if w.Nonce != nonce || w.Source != "kamailio" || w.KamailioToken == "" || w.CounterFault || w.Unattributed != 0 ||
			!slices.Equal(w.ClosedSetIDs, closed) || !slices.Equal(w.Counts, counts) {
			t.Errorf("%s: witness %+v; want sets %v closed and counts %+v", when, w, closed, counts)
		}
	}
	row := v1alpha1.WitnessCount{SetID: id, ClaimUID: want.ClaimUID, Epoch: want.Epoch, Dialogs: 1, Established: 1, TerminalOutstanding: 1}
	witness("a candidate", nil, row)

	sas[0].Spec.Candidate = false
	sas[0].Spec.Revision++
	if err := e.Apply(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	witness("out of the candidates", []int32{id}, row)

	k.kamcmd("dlg.terminate_dlg", "s:witness", "s:f-witness", "s:callee")
	k.settled("witness")
	witness("after the call", []int32{id})
}
