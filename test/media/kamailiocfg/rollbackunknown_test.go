//go:build g0a && rtpengine263 && linux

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
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// heldConn holds RTPengine's reply to the nth offer the gate sends it
// for 4.5 s, past the gate's deadline of 4 s.
type heldConn struct {
	net.Conn
	nth    int32
	offers atomic.Int32
	hold   atomic.Bool
}

func (c *heldConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("7:command5:offer")) && c.offers.Add(1) == c.nth {
		c.hold.Store(true)
	}
	return c.Conn.Write(p)
}

func (c *heldConn) Read(p []byte) (int, error) {
	if c.hold.CompareAndSwap(true, false) {
		time.Sleep(4500 * time.Millisecond) //nolint:forbidigo // the reply must come after the deadline
	}
	return c.Conn.Read(p)
}

// RTPengine applies a hold re-INVITE's offer, but its reply comes after
// the gate's deadline, so the gate answers Kamailio with an error. With
// WITH_ROLLBACK the caller gets 500 and the relay is rolled back: the media
// goes on both ways.
func TestG2RollbackOfferUnknown(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengine263Image)
	gate := serveGate(t, &heldConn{Conn: dialNG(t, r), nth: 2}, "claim-1")
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch})
	a, b := loopbackUDP(t), loopbackUDP(t)
	port := func(c *net.UDPConn) string { return strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port) }
	caller := strings.Replace(offer, "m=audio 40000", "m=audio "+port(a), 1)
	u := newUA(t, "callee", strings.Replace(answerSDP, "m=audio 50000", "m=audio "+port(b), 1))
	c := k.dial("offer-unknown", caller, u)
	fromA, fromB := relayAt(t, c.answer), relayAt(t, string(u.next(t, "INVITE")))
	if !twoWay(a, b, fromA, fromB) {
		t.Fatal("no media both ways through the relay after the call's setup")
	}
	u.re.Store(488)
	if _, m := c.send("INVITE", strings.Replace(caller, "a=sendrecv", "a=sendonly", 1)); m.Status != 500 {
		t.Errorf("re-INVITE: final response %d, want 500", m.Status)
	}
	if !twoWay(a, b, fromA, fromB) {
		t.Error("no media both ways through the same relay ports after the 500")
	}
	if n := k.value("rbk1", 1); n != "1" {
		t.Errorf("rollbacks of set 1: %s, want 1", n)
	}
	if log := k.settledLog("G4-ROLLBACK-REFUSED", "G2-RESTORE-FAILED", "G2-RESTORE-UNKNOWN"); log != "" {
		t.Errorf("the rollback after the 500 did not pass:\n%s", log)
	}
}
