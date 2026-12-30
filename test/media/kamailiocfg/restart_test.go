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
	"context"
	"crypto/md5"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// kill stops Kamailio with signal sig and starts it again on the same
// database.
func (k *g2) kill(sig string) {
	k.t.Helper()
	k.stop(sig)
	k.restart()
}

// stop sends Kamailio signal sig and waits for it to exit.
func (k *g2) stop(sig string) {
	k.t.Helper()
	argv := k.rt.Argv("kill", "--signal", sig, k.name)
	if out, err := exec.CommandContext(k.t.Context(), argv[0], argv[1:]...).CombinedOutput(); err != nil {
		k.t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	ctx, cancel := context.WithTimeout(k.t.Context(), 30*time.Second)
	defer cancel()
	if _, err := k.rt.Wait(ctx, k.name); err != nil {
		k.t.Fatalf("kamailio did not exit on SIG%s: %v", sig, err)
	}
}

// m07Call is an answered call of M07, between UAs of its own.
type m07Call struct {
	*call
	caller *ua
	set    int // whose relay holds the call's session
}

// m07Calls makes answered calls through k until the relays ms of sets 1
// and 2 have two calls each.
func m07Calls(k *g2, sig string, ms []*ngModel) []m07Call {
	k.t.Helper()
	var calls []m07Call
	on := map[int]int{}
	for i := 0; on[1] < 2 || on[2] < 2; i++ {
		if i == 20 {
			k.t.Fatalf("20 calls, %d on set 1 and %d on set 2; want two on each", on[1], on[2])
		}
		id := fmt.Sprintf("m07-%s-%d", sig, i)
		caller, callee := newUA(k.t, "", offer), newUA(k.t, "callee", answerSDP)
		caller.re.Store(200)
		callee.re.Store(200)
		c := k.dialFrom(caller, id, callee)
		c.ack()
		callee.next(k.t, "ACK")
		set := 0
		for i, m := range ms {
			if m.session(id) {
				set = i + 1
			}
		}
		if set == 0 {
			k.t.Fatalf("no relay has a session of %s", id)
		}
		on[set]++
		calls = append(calls, m07Call{call: c, caller: caller, set: set})
	}
	return calls
}

// toCaller makes msg, a request of c's callee, go to the caller's UA.
func (c m07Call) toCaller(msg string) string {
	return strings.Replace(msg, "sip:caller@127.0.0.1:9", "sip:caller@"+c.caller.addr, 1)
}

// reinvite has the caller, or else the callee, put c on hold: the other
// side gets the re-INVITE and its ACK, and the offer goes to the call's
// relay m.
func (c m07Call) reinvite(byCaller bool, m *ngModel) {
	t := c.k.t
	t.Helper()
	rid := fmt.Sprintf("%x-1-e-ro", md5.Sum([]byte(c.id)))
	if byCaller {
		c.cseq++
		c.caller.send(c.k, c.in("INVITE", c.caller.addr, hold))
		c.u.next(t, "INVITE")
		c.caller.next(t, "SIP/2.0 200")
		c.ack()
		c.u.next(t, "ACK")
		rid = fmt.Sprintf("%x-%d-c-ro", md5.Sum([]byte(c.id)), c.cseq)
	} else {
		c.u.send(c.k, c.toCaller(c.fromCallee(strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1))))
		c.caller.next(t, "INVITE")
		c.u.next(t, "SIP/2.0 200")
		ack := strings.NewReplacer("INVITE sip:", "ACK sip:", "1 INVITE", "1 ACK", ";branch=z9hG4bK-", ";branch=z9hG4bK-ack-")
		c.u.send(c.k, c.toCaller(ack.Replace(c.fromCallee(""))))
		c.caller.next(t, "ACK")
	}
	m.next(t, "offer", rid)
}

// end has the caller, or else the callee, end c with a BYE, which the
// other side gets, and checks that the call's relay m gets its delete
// with the call's Claim UID and epoch, and that no other relay of ms has
// a session of it.
func (c m07Call) end(byCaller bool, m *ngModel, ms []*ngModel) {
	t := c.k.t
	t.Helper()
	if byCaller {
		c.cseq++
		c.caller.send(c.k, c.in("BYE", c.caller.addr, ""))
		c.u.next(t, "BYE")
		c.caller.next(t, "SIP/2.0 200")
	} else {
		// After the callee's re-INVITE of CSeq 1.
		bye := strings.NewReplacer("CSeq: 1 BYE", "CSeq: 2 BYE", "-callee\r\n", "-callee-2\r\n")
		c.u.send(c.k, c.toCaller(bye.Replace(c.byeFromCallee())))
		c.caller.next(t, "BYE")
		c.u.next(t, "SIP/2.0 200")
	}
	del := m.next(t, "delete", fmt.Sprintf("7:call-id%d:%s", len(c.id), c.id))
	for _, f := range []string{fmt.Sprintf("13:dra-claim-uid7:claim-%d", c.set), fmt.Sprintf("15:dra-relay-epoch4:ep-%d", c.set)} {
		if !bytes.Contains(del, []byte(f)) {
			t.Errorf("the delete of %s has no %s:\n%s", c.id, f, del)
		}
	}
	m.noSession(t, c.id, 5*time.Second)
	for _, o := range ms {
		if o != m && o.session(c.id) {
			t.Errorf("another relay has a session of %s", c.id)
		}
	}
}

// profiles returns the number of calls in the epoch profile of each set's
// Claim UID and epoch.
func (k *g2) profiles() map[int]int {
	k.t.Helper()
	got := map[int]int{}
	for s := 1; s <= 2; s++ {
		n := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", fmt.Sprintf("s:claim-%d:ep-%d", s, s))))
		if got[s], _ = strconv.Atoi(n); n != strconv.Itoa(got[s]) {
			k.t.Fatalf("profile of set %d: %q, want a number", s, n)
		}
	}
	return got
}

// M07: Kamailio killed with SIGTERM or SIGKILL while answered calls on two
// sets run loads each call's dialog again, with the same set, Claim UID
// and epoch, and refuses new calls until the executor opens it again.
// Then a re-INVITE and a BYE of either side reach the other side, and
// each call's relay, and no other, gets its offer and delete.
func TestG2RestartKeepsCalls(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"TERM", "KILL"} {
		t.Run(sig, func(t *testing.T) {
			ms := []*ngModel{newNGModel(t), newNGModel(t)}
			k := startG2(t, ms[0].sock(1)+ms[1].sock(2))
			cands := map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"}
			k.open(cands)
			calls := m07Calls(k, sig, ms)
			dra := map[string]string{}
			for _, c := range calls {
				dra[c.id] = k.dlgVars(c.id)["dra"]
				if want := fmt.Sprintf("%d:claim-%d:ep-%d:", c.set, c.set, c.set); !strings.HasPrefix(dra[c.id], want) {
					t.Errorf("%s on set %d has dra %q, want one that starts with %s", c.id, c.set, dra[c.id], want)
				}
			}
			want := map[int]int{}
			for _, c := range calls {
				want[c.set]++
			}
			if got := k.profiles(); !maps.Equal(got, want) {
				t.Errorf("before the restart: calls by set %v, want %v", got, want)
			}

			k.kill(sig)
			for _, c := range calls {
				if got := k.dlgVars(c.id)["dra"]; got != dra[c.id] {
					t.Errorf("after the restart, %s has dra %q, want %q", c.id, got, dra[c.id])
				}
			}
			if got := k.profiles(); !maps.Equal(got, want) {
				t.Errorf("after the restart: calls by set %v, want %v", got, want)
			}
			notReady(k, "m07-"+sig+"-closed")
			k.open(cands)

			// The first call of each set is put on hold and ended by its
			// caller, the others by their callee.
			seen := map[int]bool{}
			for _, c := range calls {
				c.reinvite(!seen[c.set], ms[c.set-1])
				c.end(!seen[c.set], ms[c.set-1], ms)
				seen[c.set] = true
			}
			if !eventually(func() bool { return maps.Equal(k.profiles(), map[int]int{1: 0, 2: 0}) }) {
				t.Errorf("after every BYE: calls by set %v, want none", k.profiles())
			}
		})
	}
}

// m07Invite sends an initial INVITE of id for callee to sip from a socket
// of its own, again while no final response came, as Timer A does, and
// returns the socket and the first final response, or none once Timer B
// fired (RFC 3261 17.1.1.2, T1 500 ms).
func m07Invite(sip netip.AddrPort, id, callee string) (*net.UDPConn, []byte, error) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, nil, err
	}
	req := []byte(inviteRequest(c.LocalAddr().String(), id, callee, offer))
	buf := make([]byte, 65535)
	timerB := time.Now().Add(32 * time.Second)
	for wait := 500 * time.Millisecond; time.Now().Before(timerB); wait *= 2 {
		if _, err := c.WriteToUDP(req, net.UDPAddrFromAddrPort(sip)); err != nil {
			return c, nil, err
		}
		end := time.Now().Add(wait)
		if end.After(timerB) {
			end = timerB
		}
		if err := c.SetReadDeadline(end); err != nil {
			return c, nil, err
		}
		for {
			n, err := c.Read(buf)
			if err != nil {
				break
			}
			if m, err := sipmsg.Parse(buf[:n]); err == nil && m.CallID == id && m.Status >= 200 {
				return c, bytes.Clone(buf[:n]), nil
			}
		}
	}
	return c, nil, nil
}

// M07: initial INVITEs sent from the kill until one is answered after
// the executor opened Kamailio again are refused, with 503 or no answer,
// or complete, and then end with the relay's delete. The relay may keep
// the session of a refused one only if its last offer came before
// Kamailio exited and its 503, if any, after.
func TestG2RestartNewCalls(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"TERM", "KILL"} {
		t.Run(sig, func(t *testing.T) {
			m := newNGModel(t)
			k := startG2(t, m.sock(1))
			cands := map[int]string{1: "1:1:claim-1:ep-1"}
			k.open(cands)
			callee := newUA(t, "callee", answerSDP)
			type result struct {
				id    string
				c     *net.UDPConn
				final []byte
				err   error
				at    time.Time // of the final response
			}
			var (
				mu       sync.Mutex
				results  []result
				wg       sync.WaitGroup
				opened   atomic.Pointer[time.Time]
				answered atomic.Bool // after opened
			)
			killed := time.Now()
			wg.Go(func() {
				for i := 0; !answered.Load() && time.Since(killed) < time.Minute; i++ {
					id := fmt.Sprintf("m07-new-%s-%d", sig, i)
					wg.Go(func() {
						c, final, err := m07Invite(k.sip, id, "callee@"+callee.addr)
						if bytes.HasPrefix(final, []byte("SIP/2.0 200 ")) && opened.Load() != nil {
							answered.Store(true)
						}
						mu.Lock()
						defer mu.Unlock()
						results = append(results, result{id, c, final, err, time.Now()})
					})
					time.Sleep(200 * time.Millisecond) //nolint:forbidigo // the pace of new calls
				}
			})
			k.stop(sig)
			exited := time.Now()
			k.restart()
			ready := time.Now()
			k.open(cands)
			opened.Store(new(time.Now()))
			wg.Wait()

			first, refused := time.Time{}, 0
			for _, r := range results {
				if r.c != nil {
					t.Cleanup(func() { _ = r.c.Close() })
				}
				resp, _ := sipmsg.Parse(r.final)
				switch {
				case r.err != nil:
					t.Errorf("%s: %v", r.id, r.err)
				// Refused: 503, or Timer B fired.
				case r.final == nil || resp.Status == 503:
					at := m.lastOffer(r.id)
					lost := !at.IsZero() && at.Before(exited) && (r.final == nil || r.at.After(exited))
					if !lost && !eventually(func() bool { return !m.session(r.id) }) {
						t.Errorf("%s got %q at %v, and the relay has a session of it: offer at %v, Kamailio exited at %v",
							r.id, r.final, r.at, at, exited)
					}
					refused++
				case resp.Status == 200:
					if r.at.After(*opened.Load()) && (first.IsZero() || r.at.Before(first)) {
						first = r.at
					}
					c := &call{k: k, id: r.id, u: callee, from: r.c, route: string(recordRoute.FindSubmatch(r.final)[1]), cseq: 1}
					c.ack()
					if _, bye := c.send("BYE", ""); bye.Status != 200 {
						t.Errorf("%s: BYE got %d, want 200", r.id, bye.Status)
					}
					m.noSession(t, r.id, 5*time.Second)
				default:
					t.Errorf("%s: got\n%s\nwant 503 or 200", r.id, r.final)
				}
			}
			t.Logf("%d INVITEs, %d refused; Kamailio ready %v after the kill, opened %v, first call answered %v",
				len(results), refused, ready.Sub(killed), opened.Load().Sub(killed), first.Sub(killed))
		})
	}
}

// M07: Kamailio does not keep a call that was ringing when it stopped. The
// INVITE sent again after the restart gets 503, and the relay keeps the
// call's session: the new calls that fill the relay get none of its ports.
func TestG2RestartRinging(t *testing.T) {
	for _, sig := range []string{"TERM", "KILL"} {
		t.Run(sig, func(t *testing.T) {
			r := startRTPengine(t, g0a.RTPengineImage)
			k := startG2(t, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
			cands := map[int]string{1: "1:1:claim-1:ep-1"}
			k.open(cands)
			caller, ringer, call := newUA(t, "", ""), newRawUA(t), "m07-ringing-"+sig
			media := mediaAt(t, ringing(t, k, call, caller, ringer).b)
			k.kill(sig)
			held := r.sockets(t)
			caller.send(k, inviteRequest(caller.addr, call, "callee@"+ringer.addr, offer))
			caller.next(t, "SIP/2.0 503")
			k.open(cands)

			callee, calls := newUA(t, "callee", answerSDP), 0
			for ; ; calls++ {
				raw, m := k.inviteSDP(fmt.Sprintf("m07-fill-%s-%d", sig, calls), "callee@"+callee.addr, offer)
				if m.Status != 200 {
					break
				}
				if a, b := mediaAt(t, raw), mediaAt(t, callee.next(t, "INVITE")); a == media || b == media {
					t.Errorf("call %d got %v and %v, and %v is the ringing call's", calls, a, b, media)
				}
			}
			// Kamailio sends a delete for the call the full relay refused.
			if !eventually(func() bool { return r.commands(t, "delete") == 1 }) {
				t.Errorf("the relay got %d deletes, want the refused call's", r.commands(t, "delete"))
			}
			// Each call holds an RTP and an RTCP socket for each side.
			if n := r.sockets(t); held == 0 || calls < 60 || n != held+4*calls {
				t.Errorf("%d media sockets with %d new calls, want the ringing call's %d and 4 for each", n, calls, held)
			}
			for key, p := range k.deletes() {
				if strings.HasSuffix(p, ":"+call) {
					t.Errorf("a delete of the ringing call is recorded: %s %s", key, p)
				}
			}
		})
	}
}

// M07: a call answered but not acknowledged when Kamailio is killed keeps
// its dialog: the caller's ACK after the restart reaches the callee, and
// its BYE too, with the relay's delete.
func TestG2RestartBeforeAck(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"TERM", "KILL"} {
		t.Run(sig, func(t *testing.T) {
			m := newNGModel(t)
			k := startG2(t, m.sock(1))
			cands := map[int]string{1: "1:1:claim-1:ep-1"}
			k.open(cands)
			caller, callee := newUA(t, "", ""), newUA(t, "callee", answerSDP)
			c := m07Call{call: k.dialFrom(caller, "m07-ack-"+sig, callee), caller: caller, set: 1}
			k.kill(sig)
			k.open(cands)
			c.ack()
			callee.next(t, "ACK")
			c.end(true, m, []*ngModel{m})
		})
	}
}

// After a restart, a second INVITE with the Call-ID of a call from before it
// gets 400 as long as the call has its row. Once no such call is left,
// Kamailio no longer looks for one.
func TestG2RestartCallIDInUse(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1)+b.sock(2))
	cands := map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"}
	k.open(cands)
	kept := func() string { return rpcStructs(k.kamcmd("pv.shvGet", "kept"))[0]["value"] }
	if got := kept(); got != "0" {
		t.Errorf("kept is %s with an empty database, want 0", got)
	}
	callee := newUA(t, "callee", answerSDP)
	var calls []*call
	for _, id := range []string{"in-use", "in-use-other"} {
		calls = append(calls, k.dial(id, offer, callee))
	}
	k.restart()
	k.open(cands)
	// A call in the second of the start counts as one from before it.
	time.Sleep(time.Second) //nolint:forbidigo // that second has to pass
	again := func(tag string) int {
		_, r := k.request("INVITE "+tag, func(me string) string {
			return strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-"+tag, "tag=f-", "tag="+tag).Replace(
				inviteRequest(me, "in-use", "callee@"+callee.addr, offer))
		})
		return r.Status
	}
	if got := again("second"); got != 400 {
		t.Errorf("INVITE with the Call-ID of a call that is up: %d, want 400", got)
	}
	if _, r := k.invite("in-use-new", "callee@"+callee.addr); r.Status != 200 {
		t.Errorf("INVITE of a new call: %d, want 200", r.Status)
	}
	// The dialog module removes a call's row up to minutes after its BYE.
	end := func(c *call) {
		c.send("BYE", "")
		k.psql("kamailio", "DELETE FROM dialog WHERE callid = '"+c.id+"'")
	}
	end(calls[0])
	if got := again("third"); got != 200 {
		t.Errorf("INVITE with the Call-ID of a call without a row: %d, want 200", got)
	}
	if got := kept(); got != "1" {
		t.Errorf("kept is %s with a call from before the restart, want 1", got)
	}
	end(calls[1])
	if _, r := k.invite("in-use-last", "callee@"+callee.addr); r.Status != 200 {
		t.Errorf("INVITE of a new call: %d, want 200", r.Status)
	}
	if got := kept(); got != "0" {
		t.Errorf("kept is %s with no call from before the restart, want 0", got)
	}
}

// M07: a call whose BYE was relayed and whose delete was recorded but not
// sent yet when Kamailio is killed gets that delete after the restart,
// though its caller sends nothing more; a call still answered gets none.
func TestG2RestartSendsLostDelete(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"TERM", "KILL"} {
		t.Run(sig, func(t *testing.T) {
			m := newNGModel(t)
			// Until the kill, the delete timer runs once an hour.
			k := startCfg(t, bytes.Replace(kamailio.G2, []byte("name=del;interval=1;"), []byte("name=del;interval=3600;"), 1), uaList, m.sock(1))
			cands := map[int]string{1: "1:1:claim-1:ep-1"}
			k.open(cands)
			var calls []m07Call
			for _, id := range []string{"m07-lost-" + sig, "m07-live-" + sig} {
				caller, callee := newUA(t, "", ""), newUA(t, "callee", answerSDP)
				c := m07Call{call: k.dialFrom(caller, id, callee), caller: caller, set: 1}
				c.ack()
				callee.next(t, "ACK")
				calls = append(calls, c)
			}
			ended, live := calls[0], calls[1]
			ended.cseq++
			ended.caller.send(k, ended.in("BYE", ended.caller.addr, ""))
			ended.u.next(t, "BYE")
			ended.caller.next(t, "SIP/2.0 200")
			if got := k.psql("kamailio", "SELECT state FROM dialog WHERE callid = '"+ended.id+"'"); got != "5" || !m.session(ended.id) {
				t.Fatalf("before the kill: row state %q, relay session %v; want 5 and a session", got, m.session(ended.id))
			}
			if err := os.WriteFile(filepath.Join(k.spec.Mounts[0].Host, "g2.cfg"), kamailio.G2, 0o644); err != nil {
				t.Fatal(err)
			}
			k.kill(sig)
			k.open(cands)
			m.noSession(t, ended.id, 10*time.Second)
			wantDelete(t, k.deletes(), ended.id, 1)
			if !m.session(live.id) {
				t.Errorf("the relay lost the session of %s, which is still answered", live.id)
			}
			for key, p := range k.deletes() {
				if strings.HasSuffix(p, ":"+live.id) {
					t.Errorf("a delete of %s, which is still answered, is recorded: %s %s", live.id, key, p)
				}
			}
		})
	}
}

// The startup sweep passes over the calls this Kamailio took: one whose
// delete was sent and reclaimed gets no second delete from a sweep that
// starts over.
func TestG2SweepSkipsOwnCalls(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("pv.shvSet", "delmax", "int", "1")
	u := newUA(t, "callee", answerSDP)
	c := k.dial("sweep-own", offer, u)
	u.next(t, "ACK")
	c.send("BYE", "")
	m.next(t, "delete", c.id)
	if !eventually(func() bool { return len(k.deletes()) == 0 }) {
		t.Fatalf("the delete of %s is not reclaimed: %v", c.id, k.deletes())
	}
	if got := k.psql("kamailio", "SELECT state FROM dialog WHERE callid = '"+c.id+"'"); got != "5" {
		t.Fatalf("row state %q, want 5", got)
	}
	for len(m.got) > 0 {
		<-m.got
	}
	// As when the first round comes after the call.
	k.kamcmd("pv.shvSet", "swe", "int", "-1")
	k.kamcmd("pv.shvSet", "swi", "int", "-1")
	k.kamcmd("pv.shvSet", "swept", "int", "0")
	k.rounds(2)
	for len(m.got) > 0 {
		if r := <-m.got; ngField(r, "command") == "delete" {
			t.Errorf("the relay got another delete:\n%s", r)
		}
	}
}

// M07: after a restart, the sweep records one delete for each of more ended
// rows than one round reads, and then stops.
func TestG2RestartSweepsPages(t *testing.T) {
	m := newNGModel(t)
	// Until the kill, the delete timer runs once an hour.
	k := startCfg(t, bytes.Replace(kamailio.G2, []byte("name=del;interval=1;"), []byte("name=del;interval=3600;"), 1), uaList, m.sock(1))
	cands := map[int]string{1: "1:1:claim-1:ep-1"}
	k.open(cands)
	// 65 ended calls: one more than a round reads.
	var ids []string
	for i := range 65 {
		caller, callee := newUA(t, "", ""), newUA(t, "callee", answerSDP)
		c := m07Call{call: k.dialFrom(caller, fmt.Sprintf("m07-pages-%d", i), callee), caller: caller, set: 1}
		c.ack()
		callee.next(t, "ACK")
		c.cseq++
		c.caller.send(k, c.in("BYE", c.caller.addr, ""))
		c.u.next(t, "BYE")
		c.caller.next(t, "SIP/2.0 200")
		ids = append(ids, c.id)
	}
	if got := k.psql("kamailio", "SELECT count(*) FROM dialog WHERE state = 5"); got != "65" {
		t.Fatalf("rows in state 5: %s, want 65", got)
	}
	if err := os.WriteFile(filepath.Join(k.spec.Mounts[0].Host, "g2.cfg"), kamailio.G2, 0o644); err != nil {
		t.Fatal(err)
	}
	k.kill("TERM")
	k.open(cands)
	var deletes map[string]string
	if !eventually(func() bool {
		deletes = k.deletes()
		return len(deletes) >= len(ids)
	}) {
		t.Errorf("%d deletes recorded after the restart, want %d", len(deletes), len(ids))
	}
	for _, id := range ids {
		wantDelete(t, deletes, id, 1)
	}
	if len(deletes) != len(ids) {
		t.Errorf("%d deletes recorded, want one for each of the %d rows", len(deletes), len(ids))
	}
	if got := rpcStructs(k.kamcmd("pv.shvGet", "swept")); len(got) != 1 || got[0]["value"] != "1" {
		t.Errorf("swept after the sweep: %v, want 1", got)
	}
}
