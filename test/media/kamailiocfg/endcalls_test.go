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
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// endSet is the SetAuthority of set id, whose member is m, registered for
// claim and epoch.
func endSet(id int32, m *ngModel, claim, epoch string) v1alpha1.SetAuthority {
	return v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SetAuthorityName(id)}, Spec: v1alpha1.SetAuthoritySpec{
		SetID: id, Member: "udp:" + m.addr, Revision: 2, Term: 1, ClaimUID: claim, Epoch: epoch, Registered: true, Available: true}}
}

// answered makes call id from caller to callee, which answers 200, and
// acknowledges it.
func answered(t *testing.T, k *g2, id string, caller *ua, callee *rawUA) {
	t.Helper()
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	callee.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	(&call{k: k, id: id, u: &ua{addr: callee.addr, tag: "callee"}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}).ack()
	callee.next(t, "ACK ")
}

// apply applies set i of sas after change, which raises its revision.
func apply(t *testing.T, e *executor.Executor, sas authorities, i int, change func(*v1alpha1.SetAuthoritySpec)) {
	t.Helper()
	change(&sas[i].Spec)
	sas[i].Spec.Revision++
	if err := e.Apply(t.Context(), sas[i].Spec.SetID); err != nil {
		t.Fatal(err)
	}
}

// TestG2ExecutorEndCalls ends, through the executor, the calls of set 7,
// drained: the caller of a ringing call gets 480, both sides of an
// answered call get a BYE, and so do both sides of a call whose callee
// answered the cancel with 200, 4 s after the ACK; then the request is
// Done and the mark is gone. A call through set 8 stays up and keeps its
// relay session.
func TestG2ExecutorEndCalls(t *testing.T) {
	m7, m8 := newNGModel(t), newNGModel(t)
	k := startG2(t, m7.sock(7)+m8.sock(8))
	sas := authorities{endSet(7, m7, "claim-7", testEpoch), endSet(8, m8, "claim-8", strings.Repeat("b", 32))}
	sas[0].Spec.Candidate = true
	epochs := registrable(sas...)
	e := k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: epochs, EndpointOwnerships: owned("127.0.0.1", sas), Warn: event, Note: event})
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	epochs[0].Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: r.Incarnation}

	ringCaller, ringCallee := newUA(t, "", ""), newRawUA(t)
	inv := ringing(t, k, "end-ringing", ringCaller, ringCallee)
	crossCaller, crossCallee := newUA(t, "", ""), newRawUA(t)
	crossInv := ringing(t, k, "end-cross", crossCaller, crossCallee)
	upCaller, upCallee := newUA(t, "", ""), newRawUA(t)
	answered(t, k, "end-up", upCaller, upCallee)
	// The relay is drained; the other one takes the next call.
	apply(t, e, sas, 0, func(s *v1alpha1.SetAuthoritySpec) { s.Candidate, s.Drained = false, true })
	apply(t, e, sas, 1, func(s *v1alpha1.SetAuthoritySpec) { s.Candidate = true })
	otherCaller, otherCallee := newUA(t, "", ""), newRawUA(t)
	answered(t, k, "other-up", otherCaller, otherCallee)

	apply(t, e, sas, 0, func(s *v1alpha1.SetAuthoritySpec) { s.EndCalls = 1 })
	ringCallee.reply(ringCallee.next(t, "CANCEL "), "200 OK", "")
	ringCallee.reply(inv, "487 Request Terminated", "")
	ringCaller.next(t, "SIP/2.0 480")
	crossCallee.reply(crossCallee.next(t, "CANCEL "), "200 OK", "")
	crossCallee.reply(crossInv, "200 OK", answerSDP)
	resp := crossCaller.next(t, "SIP/2.0 200")
	(&call{k: k, id: "end-cross", u: &ua{addr: crossCallee.addr, tag: "callee"}, from: crossCaller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}).ack()
	for _, callee := range []*rawUA{upCallee, crossCallee} {
		callee.reply(callee.next(t, "BYE "), "200 OK", "")
	}
	upCaller.next(t, "BYE")
	crossCaller.next(t, "BYE")

	// The call ended before an answer has ended once its INVITE
	// transaction is gone, 32 s after its final response.
	for deadline := time.Now().Add(2 * time.Minute); sas[0].Status.EndCalls.Result == "InProgress"; time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		if time.Now().After(deadline) {
			t.Fatalf("end of calls still in progress after 2 minutes: %+v", sas[0].Status.EndCalls)
		}
		if err := e.EndCalls(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if st := sas[0].Status.EndCalls; st.Result != "Done" || st.Ended != 3 || st.CallerNotTold != 0 {
		t.Errorf("status %+v, want Done with 3 calls ended", st)
	}
	for _, call := range []string{"end-ringing", "end-cross", "end-up"} {
		m7.noSession(t, call, 5*time.Second)
	}
	if dump := k.kamcmd("htable.dump", "endc"); bytes.Contains(dump, []byte("claim-7")) {
		t.Errorf("endc still has the mark:\n%s", dump)
	}
	k.dialog("other-up")
	if !m8.session("other-up") {
		t.Error("the call through set 8 lost its relay session")
	}
	for _, got := range []chan []byte{otherCaller.got} {
		for len(got) > 0 {
			if r := <-got; bytes.HasPrefix(r, []byte("BYE ")) {
				t.Errorf("the caller of the call through set 8 got\n%s", r)
			}
		}
	}
	for len(otherCallee.got) > 0 {
		if r := <-otherCallee.got; bytes.HasPrefix(r.b, []byte("BYE ")) {
			t.Errorf("the callee of the call through set 8 got\n%s", r.b)
		}
	}
}

// TestG2ExecutorEndCallsSilent ends calls whose callees do not cooperate.
// A forked call whose second branch answered neither the INVITE nor the
// CANCEL ends by RPC, 8 s after the cancel: the caller gets 480 and a 2xx
// of that branch after it is dropped. A callee that never answers its BYE
// does not keep the request from Done.
func TestG2ExecutorEndCallsSilent(t *testing.T) {
	m := newNGModel(t)
	k := startCfg(t, forkCfg, uaList, m.sock(7))
	sas := authorities{endSet(7, m, "claim-7", testEpoch)}
	sas[0].Spec.Candidate = true
	epochs := registrable(sas...)
	e := k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: epochs, EndpointOwnerships: owned("127.0.0.1", sas), Warn: event, Note: event})
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	epochs[0].Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: r.Incarnation}

	caller, first, second := newUA(t, "", ""), newRawUA(t), newRawUA(t)
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	ring := ringing(t, k, "silent-branch", caller, first)
	silent := second.next(t, "INVITE ")
	upCaller, upCallee := newUA(t, "", ""), newRawUA(t)
	answered(t, k, "silent-bye", upCaller, upCallee)

	apply(t, e, sas, 0, func(s *v1alpha1.SetAuthoritySpec) { s.Candidate, s.Drained, s.EndCalls = false, true, 1 })
	upCallee.next(t, "BYE ")
	upCaller.next(t, "BYE")
	first.reply(first.next(t, "CANCEL "), "200 OK", "")
	first.reply(ring, "487 Request Terminated", "")

	told := false
	for deadline := time.Now().Add(3 * time.Minute); sas[0].Status.EndCalls.Result == "InProgress"; time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		if time.Now().After(deadline) {
			t.Fatalf("end of calls still in progress after 3 minutes: %+v", sas[0].Status.EndCalls)
		}
		if err := e.EndCalls(t.Context()); err != nil {
			t.Fatal(err)
		}
		if r, err := e.Load(); err != nil {
			t.Fatal(err)
		} else if !told && slices.ContainsFunc(slices.Collect(maps.Values(r.Ends[7].Dialogs)), func(d executor.Ending) bool { return d.Unanswered }) {
			caller.next(t, "SIP/2.0 480")
			second.reply(silent, "200 OK", answerSDP)
			k.dropped("silent-branch")
			told = true
		}
	}
	if !told {
		t.Error("the forked call ended without the RPC")
	}
	if st := sas[0].Status.EndCalls; st.Result != "Done" || st.Ended != 2 || st.CallerNotTold != 0 {
		t.Errorf("status %+v, want Done with 2 calls ended", st)
	}
	noFinal(t, caller)
	for _, call := range []string{"silent-branch", "silent-bye"} {
		m.noSession(t, call, 5*time.Second)
	}
}

// TestG2ExecutorEndCallsRestart kills Kamailio after it sent the BYEs of an
// end of calls and before either side ended the call. The call is back after
// the restart, and the request is Incomplete. A new request ends the call.
func TestG2ExecutorEndCallsRestart(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(7))
	sas := authorities{endSet(7, m, "claim-7", testEpoch)}
	sas[0].Spec.Candidate = true
	epochs := registrable(sas...)
	_, l := seqAPI(newNGBackend(t, false))
	kube, dir := l.kube(), t.TempDir()
	kube.SetAuthorities, kube.RelayEpochs, kube.EndpointOwnerships = sas, epochs, owned("127.0.0.1", sas)
	e, err := k.opened(dir, kube, l)
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	epochs[0].Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: r.Incarnation}
	caller, callee := newUA(t, "", ""), newRawUA(t)
	answered(t, k, "end-restart", caller, callee)
	caller.bye.Store(100)
	apply(t, e, sas, 0, func(s *v1alpha1.SetAuthoritySpec) { s.Candidate, s.Drained, s.EndCalls = false, true, 1 })
	callee.next(t, "BYE ")

	k.stop("KILL")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	for len(callee.got) > 0 {
		<-callee.got
	}
	k.restart()
	if e, err = k.opened(dir, kube, l); err != nil {
		t.Fatal(err)
	}
	if err := e.EndCalls(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := sas[0].Status.EndCalls; st.Result != "Incomplete" || st.Reason != "KamailioRestart" {
		t.Errorf("status %+v after the restart, want Incomplete for KamailioRestart", st)
	}
	k.dialog("end-restart")
	if n := len(callee.got); n != 0 {
		t.Errorf("the callee got %d messages from the restarted Kamailio before the new request", n)
	}

	caller.bye.Store(200)
	epochs[0].Status.Node.Phase = "DrainComplete"
	apply(t, e, sas, 0, func(s *v1alpha1.SetAuthoritySpec) { s.EndCalls = 2 })
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	if !eventually(func() bool {
		if err := e.EndCalls(t.Context()); err != nil {
			t.Fatal(err)
		}
		return sas[0].Status.EndCalls.Result != "InProgress"
	}) || sas[0].Status.EndCalls.Result != "Done" || sas[0].Status.EndCalls.Ended != 1 {
		t.Errorf("status %+v, want Done with 1 call ended", sas[0].Status.EndCalls)
	}
	m.noSession(t, "end-restart", 5*time.Second)
}
