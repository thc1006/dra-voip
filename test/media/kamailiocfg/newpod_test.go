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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers/containertest"
)

// newPod starts Kamailio again on a new database that holds rows alone, as
// a new Pod does: the old database went with its emptyDir.
func (k *g2) newPod(rows string) {
	k.t.Helper()
	containertest.RemoveEarly(k.t, k.rt, k.db)
	k.spec.Env = pgEnv(k.startDB(rows))
	k.restart()
}

// A new Kamailio Pod does not know the calls answered before. The BYE of
// either side still reaches the other side by its Route, but the relay
// gets no delete and keeps the call's session.
func TestG2NewPodAnsweredCalls(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	cands := map[int]string{1: "1:1:claim-1:ep-1"}
	k.open(cands)
	dial := func(id string) m07Call {
		caller, callee := newUA(t, "", ""), newUA(t, "callee", answerSDP)
		c := m07Call{call: k.dialFrom(caller, id, callee), caller: caller, set: 1}
		c.ack()
		callee.next(t, "ACK")
		return c
	}
	byCaller, byCallee := dial("newpod-caller"), dial("newpod-callee")

	k.newPod(m.sock(1))
	if list := strings.TrimSpace(string(k.kamcmd("dlg.list"))); list != "" {
		t.Fatalf("the new Pod has dialogs:\n%s", list)
	}
	k.open(cands)

	byCaller.cseq++
	byCaller.caller.send(k, byCaller.in("BYE", byCaller.caller.addr, ""))
	byCaller.u.next(t, "BYE")
	byCaller.caller.next(t, "SIP/2.0 200")
	byCallee.u.send(k, byCallee.toCaller(byCallee.byeFromCallee()))
	byCallee.caller.next(t, "BYE")
	byCallee.u.next(t, "SIP/2.0 200")

	// Deletes go out in order: that of a later call comes after any of
	// these two.
	dial("newpod-later").end(true, m, []*ngModel{m})
	for _, c := range []m07Call{byCaller, byCallee} {
		if !m.session(c.id) {
			t.Errorf("the relay got a delete of %s", c.id)
		}
		// podman reads the log from the journal, which can be seconds late.
		var l string
		if !eventuallyWithin(time.Minute, func() bool {
			l = k.logLines("G2-NO-DELETE no-dialog-variables ci=" + c.id)
			return strings.Count(l, "\n") == 1
		}) {
			t.Errorf("log of %s: %q, want one G2-NO-DELETE", c.id, l)
		}
	}
}
