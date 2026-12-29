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
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// caller returns a UDP socket for INVITEs to k. It stays open for the test:
// a late reply to a closed one can reach a backend that got its port.
func (k *g2) caller() net.Conn {
	k.t.Helper()
	c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(k.sip))
	if err != nil {
		k.t.Fatal(err)
	}
	k.t.Cleanup(func() { _ = c.Close() })
	return c
}

// offerAfter sends an initial INVITE of callID for callee from c to k and
// returns how long b waited for its offer, or false after 10 s.
func offerAfter(k *g2, c net.Conn, b *ngBackend, callID, callee string) (time.Duration, bool) {
	k.t.Helper()
	start := time.Now()
	if _, err := c.Write([]byte(inviteRequest(c.LocalAddr().String(), callID, callee, offer))); err != nil {
		k.t.Fatal(err)
	}
	timeout := time.After(10 * time.Second)
	for {
		select {
		case req := <-b.got:
			if bytes.Contains(req, []byte("7:command5:offer")) && bytes.Contains(req, []byte(callID)) {
				return time.Since(start), true
			}
		case <-timeout:
			return 0, false
		}
	}
}

// silentUDP returns the address of a socket that nothing reads: packets to
// it get no reply and no ICMP error.
func silentUDP(t *testing.T) string {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c.LocalAddr().String()
}

// TestSequenceRPCDelay is sequence 10 of #2948 for kamailio/kamailio#5237
// on the pinned 6.1.6: while the executor enables set 7's member, which
// does not answer, an offer on set 8 waits until the enable's RPC returns.
// The executor refuses the candidate and leaves Kamailio's candidates.
func TestSequenceRPCDelay(t *testing.T) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	quiet := &ngBackend{addr: silentUDP(t)}
	callee := "callee@" + silentUDP(t)
	k, c, db := seqKamailio(t, quiet.sock(7)+b.sock(8))
	_, l := seqAPI(quiet)
	e := seqExecutor(t, t.TempDir(), c, db, l.kube(), l)
	k.open(map[int]string{8: "1:1:claim-1:" + testEpoch})
	uac := k.caller()
	if d, ok := offerAfter(k, uac, b, "rpcdelay-base", callee); !ok || d > time.Second {
		t.Fatalf("offer on set 8 with no RPC running: after %v, %t; want within 1 s", d, ok)
	}
	seen := 0
	k.logErrors(&seen, false)

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		delays(t, rng)
		l.change(func(a *api) { a.set.Spec.Revision++; a.set.Spec.Candidate = true })
		lead := 100*time.Millisecond + pause(rng, 3*time.Second)
		var wg sync.WaitGroup
		var applied error
		var took time.Duration
		start := time.Now()
		wg.Go(func() {
			applied = e.Apply(t.Context(), 7)
			took = time.Since(start)
		})
		time.Sleep(lead) //nolint:forbidigo // the run's random timing
		sent := time.Since(start)
		d, ok := offerAfter(k, uac, b, fmt.Sprintf("rpcdelay-%d", run), callee)
		wg.Wait()
		t.Logf("run %d: Apply took %v; offer sent %v after it began waited %v", run, took, sent, d)
		// kamailio/kamailio#5237: the offer goes out once the enable's ping of
		// set 7 ends, about 5 s after start. Not held, it is out by about 3.1 s.
		if !ok || sent >= took || sent+d < took-time.Second {
			t.Errorf("seed %d run %d: offer on set 8 sent %v into a %v Apply came after %v (%t); kamailio/kamailio#5237 should hold it until the Apply's RPC returned",
				seed, run, sent, took, d, ok)
		}
		r, err := e.Load()
		if applied == nil || !strings.Contains(applied.Error(), "refused candidate") || err != nil || r.Sets[7].Candidate {
			t.Errorf("seed %d run %d: Apply %v, record of set 7 %+v, %v; want the candidate refused", seed, run, applied, r.Sets[7], err)
		}
		if got := rpcStructs(k.kamcmd("htable.get", "cand", "s:sets")); len(got) != 1 || got[0]["value"] != "8" {
			t.Errorf("seed %d run %d: cand sets %v, want 8 alone", seed, run, got)
		}
		// Kamailio logs the pings of set 7's member that got no reply.
		for _, l := range k.logErrors(&seen, run == runs-1) {
			if !strings.Contains(l, quiet.addr) && !strings.Contains(l, "rtpp_test(): proxy did not respond to ping") {
				t.Errorf("seed %d run %d: kamailio logged %q", seed, run, l)
			}
		}
		if t.Failed() {
			break
		}
	}
}
