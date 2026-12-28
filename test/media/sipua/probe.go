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

package sipua

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Answer is the final response to the Nth INVITE of Probe. One that got none
// has no At, Status or Reason.
type Answer struct {
	N        int
	Sent, At time.Time
	Status   int
	Reason   string
}

const (
	// probeEvery is the time between two INVITEs of Probe.
	probeEvery = 100 * time.Millisecond
	// probeTail is how long Probe refuses the INVITEs still on their way.
	probeTail = time.Second
)

// Probe sends proxy an INVITE of a new call every probeEvery, from caller's
// address to callee's, and writes each final response to w as an Answer.
// callee refuses with 486 an INVITE that proxy lets through. Probe ends
// probeTail after the first response that is no 503, and then writes an
// Answer for each INVITE without a response, but for those sent before the
// first one that got one. If ctx ends before that response, Probe returns
// an error.
func Probe(ctx context.Context, caller, callee *net.UDPConn, proxy netip.AddrPort, w io.Writer) error {
	ua, called := UA{caller, io.Discard}, UA{callee, io.Discard}
	self := caller.LocalAddr().(*net.UDPAddr).AddrPort()
	to := net.UDPAddrFromAddrPort(proxy)
	type invite struct {
		n   int
		msg Msg
		at  time.Time
	}
	open := map[string]invite{}
	var next, end time.Time
	sent, first := 0, 0
	for end.IsZero() || time.Now().Before(end) {
		if err := ctx.Err(); err != nil && end.IsZero() {
			return fmt.Errorf("no response but 503: %w", err)
		}
		if now := time.Now(); end.IsZero() && !now.Before(next) {
			i := firstInvite{user: "caller", addr: self, proxy: proxy, to: "sip:callee@" + callee.LocalAddr().String(), callID: rand.Text(),
				tag: rand.Text(), branch: newBranch(), cseq: 1, sdp: SDP(self.Addr().String())}
			sent++
			open[i.callID], next = invite{sent, i.msg(), now}, now.Add(probeEvery)
			if err := ua.Send(open[i.callID].msg, to); err != nil && !errors.Is(err, syscall.ECONNREFUSED) {
				return err
			}
		}
		m, from, err := called.Recv(probeEvery/20, func(m Msg) bool { return strings.HasPrefix(m.Start, "INVITE ") })
		if err == nil {
			err = called.Send(Reply(m, "486 Busy Here", "probe", "", ""), from)
		}
		if err != nil && !nothingYet(err) {
			return err
		}
		m, from, err = ua.Recv(probeEvery/20, Is("INVITE", true))
		if nothingYet(err) {
			continue
		}
		if err != nil {
			return err
		}
		i, ok := open[m.Get("call-id")]
		if !ok {
			continue
		}
		delete(open, m.Get("call-id"))
		code, reason, _ := strings.Cut(strings.TrimPrefix(m.Start, "SIP/2.0 "), " ")
		if first == 0 {
			first = i.n
		}
		a := Answer{N: i.n, Sent: i.at.UTC(), At: time.Now().UTC(), Reason: reason}
		if a.Status, err = strconv.Atoi(code); err != nil {
			return fmt.Errorf("response %q: %w", m.Start, err)
		}
		if err := errors.Join(ua.Send(sameTxn(i.msg, "ACK", m.Get("to")), from), json.NewEncoder(w).Encode(a)); err != nil {
			return err
		}
		if a.Status != 503 && end.IsZero() {
			end = a.At.Add(probeTail)
		}
	}
	for _, i := range open {
		if i.n < first {
			continue
		}
		if err := json.NewEncoder(w).Encode(Answer{N: i.n, Sent: i.at.UTC()}); err != nil {
			return err
		}
	}
	return nil
}

func nothingYet(err error) bool {
	return errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, syscall.ECONNREFUSED)
}
