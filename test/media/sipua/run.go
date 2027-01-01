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
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// A Call is one UA's side of a call: its SIP user, the address it takes
// SIP on, its RTP port, the proxy it sends each request to, its play file
// and its steps. A UA answers the first INVITE it gets. With a Login it
// registers at the proxy first, and answers a challenge of its INVITE.
type Call struct {
	User  string
	Login Login
	SIP   netip.AddrPort
	RTP   uint16
	Proxy netip.AddrPort
	Play  playfile.Spec
	Steps []Step
	t1    time.Duration // the timers' T1, shorter in tests; 0 means t1
	// allSteps also gets the lines of steps.jsonl, if set.
	allSteps io.Writer
}

// Run runs c on its SIP address and its RTP port at the same IP; see run.
func (c Call) Run(ctx context.Context, out string) error {
	sip, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(c.SIP))
	if err != nil {
		return err
	}
	defer func() { _ = sip.Close() }()
	return c.runOn(ctx, sip, out)
}

// runOn runs c on the SIP socket sip and on its RTP port at the same IP.
func (c Call) runOn(ctx context.Context, sip Conn, out string) error {
	rtp, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(c.SIP.Addr(), c.RTP)))
	if err != nil {
		return err
	}
	defer func() { _ = rtp.Close() }()
	return c.run(ctx, sip, rtp, out)
}

// A stepRecord is the line of steps.jsonl for one step.
type stepRecord struct {
	ID     string    `json:"id"`
	Action string    `json:"action"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Result string    `json:"result"`
	CallID string    `json:"callID,omitempty"` // an invite step's
}

// A runner is the state of a Call that runs.
type runner struct {
	Call
	ua      UA
	self    netip.AddrPort
	proxy   *net.UDPAddr
	sdp     sdpSession
	dlg     *dialog
	callID  string     // of our first INVITE
	client  *clientTxn // our request in progress
	cancel  *clientTxn // our CANCEL of the first INVITE
	server  *serverTxn // the last INVITE we answered
	peer    *net.UDPAddr
	ack     Msg      // the ACK of the last 2xx we got
	holds   bool     // an ack step has not sent it yet
	bye     received // the peer's BYE, whose 200 an answerbye step may hold
	media   *media
	refuse  time.Time // when tick sends the held response, if set
	steps   *json.Encoder
	step    int
	start   time.Time // of the step that runs
	running bool
	arm     bool // the next step waits for its trigger
	ending  bool // the call ends: no step starts
	met     int  // steps met
	done    bool
	// rejected is set once a reject step has refused the first INVITE: the
	// UA stays for its ACK.
	rejected bool
}

// run runs c on the sockets sip and rtp until its call ends. When ctx ends
// or a step fails, a BYE ends the call, or a CANCEL once our first INVITE
// has a provisional response; with none, Timer B ends the INVITE. A first
// INVITE whose 200 an answer step still holds gets a 480 instead, or a
// 487 when its caller cancels it. It
// writes sip.log, rtp-out.tsv, rtp-in.tsv, recv.wav and steps.jsonl into
// out. With a Login it also makes Registered once it has registered. It
// fails when the registration, a step or a write did.
func (c Call) run(ctx context.Context, sip Conn, rtp *net.UDPConn, out string) (err error) {
	logs := map[string]*logQueue{}
	defer func() { err = errors.Join(err, closeLogs(logs)) }()
	for _, name := range []string{"sip.log", "rtp-out.tsv", "rtp-in.tsv", "steps.jsonl"} {
		f, err := os.Create(filepath.Join(out, name))
		if err != nil {
			return err
		}
		logs[name] = newLogQueue(f, queueLines)
	}
	r := &runner{Call: c, ua: UA{sip, logs["sip.log"]}, self: sip.LocalAddr().(*net.UDPAddr).AddrPort(),
		proxy: net.UDPAddrFromAddrPort(c.Proxy), steps: json.NewEncoder(io.MultiWriter(logs["steps.jsonl"], cmp.Or(c.allSteps, io.Discard))), arm: len(c.Steps) > 0}
	r.t1 = cmp.Or(r.t1, t1)
	r.sdp = sdpSession{ip: r.self.Addr().String(), id: strconv.FormatInt(time.Now().Unix(), 10)}
	r.media = newMedia(rtp, c.Play, logs["rtp-out.tsv"], logs["rtp-in.tsv"])
	var regErr error
	if r.Login != (Login{}) {
		if regErr = r.register(ctx); regErr == nil {
			regErr = os.WriteFile(filepath.Join(out, Registered), nil, 0o644)
		}
	}
	if regErr == nil {
		r.loop(ctx)
	}
	pcm, err := r.media.close()
	if err == nil {
		err = wav.Write(filepath.Join(out, "recv.wav"), 8000, pcm)
	}
	if err == nil && r.met < len(c.Steps) {
		err = fmt.Errorf("%d of %d steps met", r.met, len(c.Steps))
	}
	return errors.Join(regErr, err)
}

type received struct {
	m    Msg
	from *net.UDPAddr
}

// loop takes the UA's messages, timers and triggers until r is done. Its
// messages and triggers outlive ctx, so that a BYE can end the call.
func (r *runner) loop(ctx context.Context) {
	inner, cancel := context.WithCancel(context.WithoutCancel(ctx))
	msgs := make(chan received)
	reading := make(chan struct{})
	defer func() {
		cancel()
		<-reading
	}()
	go func() {
		defer close(reading)
		for inner.Err() == nil {
			m, from, err := r.ua.Recv(100*time.Millisecond, func(Msg) bool { return true })
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				continue
			}
			select {
			case msgs <- received{m, from}:
			case <-inner.Done():
			}
		}
	}()
	fired := make(chan error, 1)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	stop := ctx.Done()
	for !r.done {
		if r.arm {
			r.arm = false
			s := r.Steps[r.step]
			var delay time.Duration
			if s.Action == "bye" || s.Action == "invite" && s.Cancel == "" {
				delay = s.Delay
			}
			switch {
			case s.File != "":
				go func() {
					err := waitFile(inner, s.File, s.Timeout)
					if err != nil {
						delay = 0
					}
					time.AfterFunc(delay, func() { fired <- err })
				}()
			case delay > 0:
				time.AfterFunc(delay, func() { fired <- nil })
			default:
				r.begin()
			}
			continue
		}
		select {
		case in := <-msgs:
			r.take(in.m, in.from)
		case now := <-tick.C:
			r.tick(now)
		case err := <-fired:
			switch {
			case r.ending:
			case err != nil:
				r.end(err.Error(), false)
			default:
				r.begin()
			}
		case <-stop:
			stop = nil
			r.hangUp()
		}
	}
}

// begin starts the step r.step.
func (r *runner) begin() {
	s := r.Steps[r.step]
	r.start, r.running = time.Now(), true
	switch {
	case s.Action == "invite":
		r.callID = cmp.Or(s.CallID, rand.Text())
		r.request(firstInvite{user: r.User, domain: r.Login.Realm, addr: r.self, to: s.To, proxy: r.Proxy, callID: r.callID,
			tag: rand.Text(), branch: newBranch(), cseq: 1, sdp: r.offer(s)}.msg())
		if s.Cancel == "early" && s.Delay == 0 {
			// RFC 3261 section 9.1 has a UA wait for a provisional response.
			r.sendCancel(cancel(r.client.req))
		}
	case s.Action == "answerbye":
		if r.bye.from != nil {
			r.answerBye()
		}
	case s.Action == "ack":
		r.sendAck()
		r.end("sent", true)
	case slices.Contains([]string{"refuse", "cross", "reject", "ring", "silent"}, s.Action):
		// It waits for an INVITE, a CANCEL or its delay.
	case s.Action == "answer":
		// The first INVITE's 200, now or once it comes, or a delay after
		// the INVITE.
		r.refuse = r.start
	case r.dlg == nil:
		r.end("no call", false)
	case s.Action == "reinvite":
		r.cancel = nil
		m := r.dlg.request("INVITE", newBranch())
		m.Body = r.offer(s)
		r.request(m)
	default:
		r.ending = true
		r.request(r.dlg.request("BYE", newBranch()))
	}
}

// end records the end of the step that runs with result, and arms the next
// step or, when it failed, ends the call.
func (r *runner) end(result string, ok bool) {
	s := r.Steps[r.step]
	rec := stepRecord{ID: s.ID, Action: s.Action, Start: r.start, End: time.Now(), Result: result}
	if s.Action == "invite" {
		rec.CallID = r.callID
	}
	_ = r.steps.Encode(rec)
	r.step++
	r.running = false
	if ok {
		r.met++
	} else {
		r.hangUp()
	}
	r.arm = !r.ending && r.step < len(r.Steps)
}

// hangUp ends the step that runs, and the call with a BYE, or r when there
// is no call. A BYE already on its way, such as a bye step's, ends both;
// so does the final response to our first INVITE, which hangUp cancels.
func (r *runner) hangUp() {
	switch {
	case r.ending:
	case r.running:
		r.end("stopped", false)
	case r.bye.from != nil:
		r.answerBye()
	case r.dlg == nil && r.client != nil:
		r.ending = true
		r.cancelInvite()
	case r.dlg == nil:
		r.ending, r.done = true, true
	case r.unanswered():
		_, tag, _ := strings.Cut(r.dlg.local, ";tag=")
		_ = r.ua.Send(Reply(r.server.req, "480 Temporarily Unavailable", tag, "", ""), r.peer)
		r.ending, r.done = true, true
	default:
		r.ending = true
		if r.holds {
			r.sendAck()
		}
		r.request(r.dlg.request("BYE", newBranch()))
	}
}

// sendAck sends the ACK of the last 2xx we got.
func (r *runner) sendAck() {
	r.holds = false
	_ = r.ua.Send(r.ack, r.proxy)
}

// unanswered reports whether a step holds the answer to the first INVITE.
func (r *runner) unanswered() bool {
	return r.server != nil && r.server.held.Start != "" && !strings.Contains(r.server.req.Get("to"), ";tag=")
}

// cancelInvite sends the CANCEL of our first INVITE, once its transaction
// lets it, and again only when an early one failed.
func (r *runner) cancelInvite() {
	if r.canceling() {
		return
	}
	if m, ok := r.client.cancel(r.t1, time.Now()); ok {
		r.sendCancel(m)
	}
}

// canceling reports whether we sent a CANCEL that has not failed.
func (r *runner) canceling() bool {
	return r.cancel != nil && (r.cancel.final.Start == "" || strings.HasPrefix(r.cancel.final.Start, "SIP/2.0 2"))
}

func (r *runner) sendCancel(m Msg) {
	r.cancel = newClientTxn(m, r.t1, time.Now())
	_ = r.ua.Send(m, r.proxy)
}

func newBranch() string { return "z9hG4bK" + rand.Text() }

// request sends m to the proxy on a new client transaction.
func (r *runner) request(m Msg) {
	r.client = newClientTxn(m, r.t1, time.Now())
	_ = r.ua.Send(m, r.proxy)
}

// offer is our next SDP offer, as step s asks for it.
func (r *runner) offer(s Step) string {
	media := []sdpMedia{{"audio", r.media.port(), []int{s.Payload}, cmp.Or(s.Dir, "sendrecv")}}
	if s.Video != 0 {
		media = append(media, sdpMedia{"video", s.Video, []int{96}, ""})
	}
	sdp, _ := r.sdp.next(media...) // each payload type check allows has an rtpmap
	return sdp
}

func (r *runner) contact() string { return "<sip:" + r.User + "@" + r.self.String() + ">" }

// take handles a message that came from from.
func (r *runner) take(m Msg, from *net.UDPAddr) {
	if r.running && r.Steps[r.step].Action == "silent" {
		return
	}
	method, _, _ := strings.Cut(m.Start, " ")
	switch method {
	case "SIP/2.0":
		r.response(m)
	case "INVITE":
		r.invite(m, from)
	case "ACK":
		if r.server != nil {
			r.server.take(m)
		}
	case "CANCEL":
		r.canceled(m, from)
	case "BYE":
		if r.dlg == nil || m.Get("call-id") != r.dlg.callID {
			return
		}
		r.bye = received{m, from}
		r.media.set(false, nil, 0)
		if r.running || r.step == len(r.Steps) || r.Steps[r.step].Action != "answerbye" {
			r.answerBye()
		}
	}
}

// answerBye sends the 200 to the peer's last BYE, which ends the call.
func (r *runner) answerBye() {
	_ = r.ua.Send(Reply(r.bye.m, "200 OK", "", "", ""), r.bye.from)
	r.ending, r.done = true, true
	switch {
	case !r.running:
	case r.Steps[r.step].Action == "answerbye":
		r.end("200 OK", true)
	default:
		r.end("ended by peer", false)
	}
}

// response handles a response to our request in progress, or one that
// resendAck acknowledges.
func (r *runner) response(m Msg) {
	if r.cancel != nil {
		if ok, _ := r.cancel.take(m); ok {
			return
		}
	}
	if r.client == nil {
		r.resendAck(m)
		return
	}
	ok, ack := r.client.take(m)
	if ack.Start != "" {
		_ = r.ua.Send(ack, r.proxy)
	}
	switch {
	case !ok:
		r.resendAck(m)
	case r.client.final.Start != "":
		r.final(r.client.req, r.client.final)
	case r.ending, r.running && r.Steps[r.step].Cancel == "ringing" && strings.HasPrefix(m.Start, "SIP/2.0 180 "):
		// A provisional response to the first INVITE, which a stop or its
		// step cancels.
		r.cancelInvite()
	}
}

// final handles the final response resp to our request req.
func (r *runner) final(req, resp Msg) {
	r.client = nil
	if r.Login != (Login{}) && r.dlg == nil && r.cancel == nil && !r.ending && challenged(req, resp) {
		if m, err := r.Login.authorize(req, resp, r.User, newBranch()); err == nil {
			r.request(m)
			return
		}
	}
	ok := strings.HasPrefix(resp.Start, "SIP/2.0 2")
	switch {
	case cseqMethod(req) == "BYE":
		// The call ends with a BYE, whatever its answer (RFC 3261 section 15.1.1).
		r.ending, r.done = true, true
	case ok:
		if r.dlg == nil {
			r.dlg = uacDialog(req, resp)
			if r.running && r.Steps[r.step].Cancel == "answered" {
				// Against RFC 3261 section 9.1, to cross the 200.
				r.sendCancel(cancel(req))
			}
		}
		n, _ := strconv.Atoi(cseqNum(req))
		r.ack = r.dlg.ack(n, newBranch())
		if next := r.step + 1; r.running && next < len(r.Steps) && r.Steps[next].Action == "ack" {
			r.holds = true
		} else {
			r.sendAck()
		}
		r.answered(resp.Body)
	case cseqMethod(req) == "INVITE":
		// The next offer gets a new version, even one like the refused offer.
		r.sdp.media = ""
	}
	if r.ending && cseqMethod(req) == "INVITE" {
		// The first INVITE, canceled, has ended; a 2xx crossed the CANCEL.
		r.cancel = nil
		if r.dlg == nil {
			r.done = true
		} else {
			r.request(r.dlg.request("BYE", newBranch()))
		}
	}
	if !r.running {
		return
	}
	if r.dlg == nil {
		// The first INVITE was refused, so no call goes on.
		r.ending, r.done = true, true
	}
	want := "SIP/2.0 2"
	if code := r.Steps[r.step].Code; code != 0 {
		want = fmt.Sprintf("SIP/2.0 %d ", code)
	}
	r.end(resp.Start, strings.HasPrefix(resp.Start, want))
}

// resendAck acknowledges a final response to our INVITE that our request
// in progress does not take, for as long as the call lasts: a copy of the
// 2xx we acknowledged last with the same ACK, another 2xx, such as one to
// a re-INVITE given up when the call began to end, with an ACK of its
// own, and a refusal of a re-INVITE with the ACK of its transaction (RFC
// 3261 sections 13.2.2.4 and 17.1.1.2). While an ack step holds the ACK,
// it sends none.
func (r *runner) resendAck(m Msg) {
	if r.holds || cseqMethod(m) != "INVITE" || strings.HasPrefix(m.Start, "SIP/2.0 1") || r.dlg == nil || m.Get("call-id") != r.dlg.callID {
		return
	}
	n, _ := strconv.Atoi(cseqNum(m))
	ack := r.dlg.build("ACK", Branch(m), n)
	switch {
	case !strings.HasPrefix(m.Start, "SIP/2.0 2"):
	case cseqNum(m) == cseqNum(r.ack):
		ack = r.ack
	default:
		ack = r.dlg.ack(n, newBranch())
	}
	_ = r.ua.Send(ack, r.proxy)
}

// invite answers an INVITE: the first with 180 and 200, which an answer
// step holds until it starts, a re-INVITE of our call with 200, each with
// the answer to its offer in the direction that pairs with the offer's,
// or with the refusal of the refuse step that runs, one that comes after
// our BYE with 481, and a copy with what we sent last.
func (r *runner) invite(m Msg, from *net.UDPAddr) {
	if r.server != nil {
		if ok, resend := r.server.take(m); ok {
			if resend {
				_ = r.ua.Send(r.server.last, r.peer)
			}
			return
		}
	}
	tag := ""
	switch {
	case r.dlg == nil:
		tag = rand.Text()
		r.dlg = uasDialog(m, tag, r.contact(), "SIP/2.0/UDP "+r.self.String())
	case m.Get("call-id") != r.dlg.callID:
		return
	}
	now := time.Now()
	r.server, r.peer = &serverTxn{req: m, t1: r.t1}, from
	n, _ := strconv.Atoi(cseqNum(m))
	if n < r.dlg.rcseq {
		// Out of order (RFC 3261 section 12.2.2), with a Retry-After as
		// section 14.2 picks one.
		resp, _ := refusal(m, 500, "")
		resp.Hdrs = append(resp.Hdrs, [2]string{"retry-after", strconv.Itoa(mrand.IntN(11))})
		r.server.respond(resp, now)
		_ = r.ua.Send(resp, from)
		return
	}
	r.dlg.rcseq = n
	if r.ending && tag == "" {
		// Our BYE has ended the call (RFC 5407 section 3.2.2).
		resp := Reply(m, "481 Call/Transaction Does Not Exist", "", "", "")
		r.server.respond(resp, now)
		_ = r.ua.Send(resp, from)
		return
	}
	refuses := "refuse"
	if tag != "" {
		refuses = "reject"
		ringing := Reply(m, "180 Ringing", tag, r.contact(), "")
		r.server.respond(ringing, now)
		_ = r.ua.Send(ringing, from)
	}
	if r.running && r.Steps[r.step].Action == refuses {
		s := r.Steps[r.step]
		r.server.held, _ = refusal(m, s.Code, tag)
		if s.Code == 487 {
			// Kamailio passes on a CANCEL only after a provisional response.
			trying := Reply(m, "100 Trying", "", "", "")
			r.server.respond(trying, now)
			_ = r.ua.Send(trying, from)
			return
		}
		r.refuse = now.Add(s.Delay)
		return
	}
	offer, err := sipmsg.ParseSDP([]byte(m.Body))
	dir, pt := "sendrecv", payloadType(offer)
	switch {
	case err != nil || offer.Audio == nil:
	case offer.ConnAddr.IsUnspecified():
		// A hold of RFC 2543 (RFC 3264 section 8.4).
		dir = "inactive"
	default:
		dir = answerDir(offer.Audio.Dir)
	}
	sdp, _ := r.sdp.next(sdpMedia{"audio", r.media.port(), []int{pt}, dir}) // each codec has an rtpmap
	ok := Reply(m, "200 OK", tag, r.contact(), sdp)
	if tag != "" && len(r.Steps) > 0 && slices.Contains([]string{"answer", "cross", "ring"}, r.Steps[0].Action) {
		r.server.held = ok
		if s := r.Steps[0]; s.Delay > 0 {
			r.refuse = now.Add(s.Delay)
		}
		return
	}
	// A hold stops the media before its 200.
	r.answered(m.Body)
	r.server.respond(ok, now)
	_ = r.ua.Send(ok, from)
}

// canceled answers a CANCEL (RFC 3261 section 9.2). The 487 to an INVITE
// whose answer a step holds ends that step, and r when it was the first. A
// cross step sends the held 200 first, so the INVITE gets no 487.
func (r *runner) canceled(m Msg, from *net.UDPAddr) {
	if r.running && r.Steps[r.step].Action == "cross" && r.server != nil {
		r.release(time.Now())
	}
	var ok bool
	var toCancel, toInvite Msg
	if r.server != nil {
		_, tag, _ := strings.Cut(r.dlg.local, ";tag=")
		ok, toCancel, toInvite = r.server.cancel(m, tag, time.Now())
	}
	if !ok {
		_ = r.ua.Send(Reply(m, "481 Call/Transaction Does Not Exist", "", "", ""), from)
		return
	}
	_ = r.ua.Send(toCancel, from)
	if toInvite.Start == "" {
		return
	}
	if r.unanswered() {
		r.ending, r.done = true, true
	}
	r.server.held, r.refuse = Msg{}, time.Time{}
	_ = r.ua.Send(toInvite, r.peer)
	if r.running {
		s := r.Steps[r.step]
		r.end("canceled", s.Action == "ring" || s.Code == 487)
	}
}

// payloadType is the first codec of s that the UA speaks, or PCMU.
func payloadType(s sipmsg.SDP) int {
	if s.Audio != nil {
		for _, pt := range s.Audio.PayloadTypes {
			if _, ok := codecs[int(pt)]; ok {
				return int(pt)
			}
		}
	}
	return 0
}

// answered sets the media by the peer's SDP sdp, which pairs with our
// last: the UA sends while the peer receives, in the SDP's codec.
func (r *runner) answered(sdp string) {
	p, err := sipmsg.ParseSDP([]byte(sdp))
	if err != nil || p.Audio == nil || p.Audio.Dir == "sendonly" || p.Audio.Dir == "inactive" || p.ConnAddr.IsUnspecified() {
		r.media.set(false, nil, 0)
		return
	}
	r.media.set(true, net.UDPAddrFromAddrPort(netip.AddrPortFrom(p.ConnAddr, p.Audio.Port)), payloadType(p))
}

// tick sends our request or the last INVITE's final response again when
// their timers say so, and a held response when its time has come, fails
// the step whose request timed out, and ends a silent step.
func (r *runner) tick(now time.Time) {
	if r.running && r.Steps[r.step].Action == "silent" && !now.Before(r.start.Add(r.Steps[r.step].Delay)) {
		r.ending, r.done = true, true
		r.end("silent", true)
		return
	}
	if r.running && r.cancel == nil && r.client != nil && !now.Before(r.start.Add(r.Steps[r.step].Delay)) {
		switch r.Steps[r.step].Cancel {
		case "early":
			r.sendCancel(cancel(r.client.req))
		case "pending":
			r.cancelInvite()
		}
	}
	if r.client != nil {
		if r.canceling() && r.client.end.IsZero() {
			// The INVITE's first provisional response came after an early
			// CANCEL. The end is that of clientTxn.cancel.
			r.client.end = now.Add(64 * r.t1)
		}
		resend, timedOut := r.client.tick(now)
		if resend {
			_ = r.ua.Send(r.client.req, r.proxy)
		}
		if timedOut {
			r.final(r.client.req, r.client.final)
		}
	}
	if r.cancel != nil {
		if resend, _ := r.cancel.tick(now); resend {
			_ = r.ua.Send(r.cancel.req, r.proxy)
		}
	}
	if r.server != nil {
		resend, timedOut := r.server.tick(now)
		if resend {
			_ = r.ua.Send(r.server.last, r.peer)
		}
		if r.rejected && (r.server.acked || timedOut) {
			r.done = true
		}
		if r.server.held.Start != "" && !r.refuse.IsZero() && !now.Before(r.refuse) {
			r.refuse = time.Time{}
			r.release(now)
		}
	}
}

// release sends the held response and ends the step that holds it.
func (r *runner) release(now time.Time) {
	resp := r.server.release(now)
	if strings.HasPrefix(resp.Start, "SIP/2.0 2") {
		r.answered(r.server.req.Body)
	}
	_ = r.ua.Send(resp, r.peer)
	// A stopped refuse step has ended already.
	if r.running {
		r.rejected = r.Steps[r.step].Action == "reject"
		r.ending = r.rejected
		r.end(resp.Start, true)
	}
}
