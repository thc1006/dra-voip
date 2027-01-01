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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// lineCount is the number of complete lines in file.
func lineCount(t *testing.T, file string) int {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func TestAnswerCall(t *testing.T) {
	sip, rtpB := listen(t), listen(t)
	callee := Call{User: "ua-b", Play: playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 60}}
	out := t.TempDir()
	done := make(chan error, 1)
	go func() { done <- callee.run(t.Context(), sip, rtpB, out) }()

	a, media := UA{listen(t), io.Discard}, listen(t)
	b := sip.LocalAddr().(*net.UDPAddr)
	ip := "127.0.0.1"
	sdp := sdpSession{ip: ip, id: "1"}
	offer := func(dir string) string {
		s, _ := sdp.next(sdpMedia{"audio", media.LocalAddr().(*net.UDPAddr).Port, []int{0}, dir})
		return s
	}
	inv := firstInvite{user: "ua-a", addr: a.Conn.LocalAddr().(*net.UDPAddr).AddrPort(), to: "sip:ua-b@" + ip, proxy: b.AddrPort(),
		callID: "c1", tag: "1", branch: "z9hG4bKi", cseq: 1, sdp: offer("sendrecv")}.msg()
	// next returns the next response to req.
	next := func(req Msg) Msg {
		t.Helper()
		m, _, err := a.Recv(30*time.Second, func(m Msg) bool { return strings.HasPrefix(m.Start, "SIP/2.0 ") && m.Get("cseq") == req.Get("cseq") })
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	// exchange sends req and returns its responses up to the final one.
	exchange := func(req Msg) []Msg {
		t.Helper()
		if err := a.Send(req, b); err != nil {
			t.Fatal(err)
		}
		got := []Msg{next(req)}
		for strings.HasPrefix(got[len(got)-1].Start, "SIP/2.0 1") {
			got = append(got, next(req))
		}
		return got
	}
	// answer checks that resp answers with SDP version v in direction dir
	// at the callee's RTP port.
	answer := func(resp Msg, v uint64, dir string) {
		t.Helper()
		if s, err := sipmsg.ParseSDP([]byte(resp.Body)); err != nil || s.Version != v || s.Audio == nil || s.Audio.Dir != dir ||
			int(s.Audio.Port) != rtpB.LocalAddr().(*net.UDPAddr).Port {
			t.Errorf("answer %s: %+v, %v; want version %d, %s at the callee's RTP port", resp.Summary(), s, err, v, dir)
		}
	}
	// ack acknowledges the 2xx to the INVITE req.
	ack := func(d *dialog, req Msg) {
		t.Helper()
		n, _ := strconv.Atoi(cseqNum(req))
		if err := a.Send(d.ack(n, "z9hG4bKa"+cseqNum(req)), b); err != nil {
			t.Fatal(err)
		}
	}
	buf := make([]byte, 2048)
	read := 0 // packets read
	packet := func() rtp.Header {
		t.Helper()
		read++
		_ = media.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := media.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		h, _, _ := rtp.Parse(buf[:n])
		return h
	}

	got := exchange(inv)
	contact := "<sip:ua-b@" + b.String() + ">"
	if len(got) != 2 || got[0].Start != "SIP/2.0 180 Ringing" || got[1].Start != "SIP/2.0 200 OK" || got[1].Get("to") != got[0].Get("to") ||
		!strings.Contains(got[1].Get("to"), ";tag=") || got[1].Get("contact") != contact {
		t.Fatalf("INVITE answered %+v, want 180 and 200 with one To tag and Contact %s", got, contact)
	}
	answer(got[1], 1, "sendrecv")
	// Until the ACK, Timer G sends the 200 again.
	if again := next(inv); string(again.Bytes()) != string(got[1].Bytes()) {
		t.Errorf("the 200 again before the ACK: %q, want the same 200", again.Bytes())
	}
	d := uacDialog(inv, got[1])
	ack(d, inv)
	// After the ACK the 200 goes again only for a copy of the INVITE.
	if again := exchange(inv); string(again[len(again)-1].Bytes()) != string(got[1].Bytes()) {
		t.Errorf("a copy of the INVITE answered %q, want the same 200", again[len(again)-1].Bytes())
	}
	first := packet()
	// Another call's INVITE and BYE, which the callee leaves unanswered.
	for _, m := range []string{"INVITE", "BYE"} {
		other := d.request(m, "z9hG4bKo"+m)
		other.Hdrs = append(slices.DeleteFunc(other.Hdrs, func(h [2]string) bool { return h[0] == "call-id" || h[0] == "cseq" }),
			[2]string{"call-id", "c2"}, [2]string{"cseq", "70 " + m})
		if err := a.Send(other, b); err != nil {
			t.Fatal(err)
		}
	}

	hold := d.request("INVITE", "z9hG4bKh")
	hold.Body = offer("sendonly")
	got = exchange(hold)
	answer(got[0], 2, "recvonly")
	// quiet reads packets until none comes for 100 ms.
	quiet := func(hold string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; read++ {
			_ = media.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			if _, err := media.Read(buf); err != nil {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("RTP from the callee for 10 s during %s", hold)
			}
		}
	}
	quiet("the hold")
	sent := read
	ack(d, hold)

	resume := d.request("INVITE", "z9hG4bKr")
	resume.Body = offer("sendrecv")
	answer(exchange(resume)[0], 3, "sendrecv")
	ack(d, resume)
	if h := packet(); h.SSRC != first.SSRC || h.Seq != first.Seq+uint16(sent) || !h.Marker {
		t.Errorf("first packet after the resume %+v, want packet %d of the stream that began %+v, with a marker", h, sent, first)
	}

	// A hold of RFC 2543: address 0.0.0.0, no direction.
	hold2543 := d.request("INVITE", "z9hG4bKz")
	hold2543.Body = strings.Replace(offer(""), "c=IN IP4 "+ip, "c=IN IP4 0.0.0.0", 1)
	answer(exchange(hold2543)[0], 4, "inactive")
	quiet("the hold to 0.0.0.0")
	ack(d, hold2543)

	// A re-INVITE older than the last one is out of order.
	old := d.request("INVITE", "z9hG4bKold")
	old.Hdrs = append(slices.DeleteFunc(old.Hdrs, func(h [2]string) bool { return h[0] == "cseq" }), [2]string{"cseq", "2 INVITE"})
	old.Body = offer("inactive")
	got = exchange(old)
	if s, err := strconv.Atoi(got[0].Get("retry-after")); got[0].Start != "SIP/2.0 500 Server Internal Error" || err != nil || s < 0 || s > 10 || got[0].Body != "" {
		t.Errorf("re-INVITE with CSeq 2 answered %+v, want 500 with a Retry-After of 0 to 10 s and no SDP", got[0])
	}
	// Timer G sends the 500 again, too.
	if again := next(old); string(again.Bytes()) != string(got[0].Bytes()) {
		t.Errorf("the 500 again before the ACK: %q, want the same 500", again.Bytes())
	}
	if err := a.Send(sameTxn(old, "ACK", got[0].Get("to")), b); err != nil {
		t.Fatal(err)
	}

	if got := exchange(d.request("BYE", "z9hG4bKe")); got[0].Start != "SIP/2.0 200 OK" {
		t.Errorf("BYE answered %q, want 200", got[0].Start)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the callee still runs 30 s after the BYE")
	}
	// logged returns the time of the first line of sip.log that contains what.
	logged := func(what string) time.Time {
		t.Helper()
		for _, l := range fileLines(t, filepath.Join(out, "sip.log")) {
			if strings.Contains(l, what) {
				at, err := time.Parse(time.RFC3339Nano, strings.Fields(l)[0])
				if err != nil {
					t.Fatal(err)
				}
				return at
			}
		}
		t.Fatalf("no %q in sip.log", what)
		return time.Time{}
	}
	// The callee stops before its 200 to a hold.
	held, resumed := logged("send SIP/2.0 200 OK ("+hold.Get("cseq")+")"), logged("("+resume.Get("cseq")+")")
	held2543 := logged("send SIP/2.0 200 OK (" + hold2543.Get("cseq") + ")")
	for _, at := range sentAt(t, out) {
		if at.After(held) && at.Before(resumed) || at.After(held2543) {
			t.Errorf("the callee sent RTP at %v, held from %v to %v and from %v", at, held, resumed, held2543)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "recv.wav")); err != nil {
		t.Error(err)
	}
	if log, err := os.ReadFile(filepath.Join(out, "sip.log")); err != nil || strings.Contains(string(log), "send SIP/2.0 200 OK (70 ") {
		t.Errorf("sip.log, %v:\n%s\nwant no answer to call c2", err, log)
	}
}

// fileLines returns the complete lines of file, without their newlines.
func fileLines(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for l := range strings.Lines(string(b)) {
		if l, ok := strings.CutSuffix(l, "\n"); ok {
			out = append(out, l)
		}
	}
	return out
}

// waitFor polls cond until it holds, for at most 30 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	end := time.After(30 * time.Second)
	for !cond() {
		select {
		case <-tick.C:
		case <-end:
			t.Fatalf("no %s after 30 s", what)
		}
	}
}

// acks counts the ACKs of CSeq number n that p got.
func (p *fakeProxy) acks(n string) int {
	return len(slices.DeleteFunc(p.seen(), func(m Msg) bool { return m.Get("cseq") != n+" ACK" }))
}

// steps reads the records of steps.jsonl in dir.
func steps(t *testing.T, dir string) []stepRecord {
	t.Helper()
	var out []stepRecord
	for _, l := range fileLines(t, filepath.Join(dir, "steps.jsonl")) {
		var s stepRecord
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestRunLogWriteError(t *testing.T) {
	for _, name := range []string{"sip.log", "steps.jsonl"} {
		out, nobody := t.TempDir(), listen(t)
		if err := os.Symlink("/dev/full", filepath.Join(out, name)); err != nil {
			t.Fatal(err)
		}
		// Nobody answers the INVITE, so the step ends on Timer B.
		c := Call{User: "ua-a", Proxy: nobody.LocalAddr().(*net.UDPAddr).AddrPort(), t1: time.Millisecond,
			Steps: []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}}}
		if err := c.run(t.Context(), listen(t), listen(t), out); !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), name+": ") {
			t.Errorf("run with a full %s = %v, want ENOSPC for it", name, err)
		}
	}
}

// A scriptedCall is a call from a caller with steps to a callee, through a
// fake proxy, on loopback.
type scriptedCall struct {
	proxy      *fakeProxy
	outA, outB string
	doneA      chan error
	doneB      chan error
	cancel     context.CancelFunc // stops both UAs
	stopCaller context.CancelFunc
	stopCallee context.CancelFunc
	caller     *net.UDPAddr // its SIP address
}

// startCall starts a call whose caller and callee run their steps and
// whose proxy refuses what refuse gives a status for.
func startCall(t *testing.T, steps, calleeSteps []Step, refuse func(Msg) string) scriptedCall {
	t.Helper()
	sipA, rtpA, sipB, rtpB := listen(t), listen(t), listen(t), listen(t)
	ctx, cancel := context.WithCancel(t.Context())
	uas := map[string]*net.UDPAddr{"ua-a": sipA.LocalAddr().(*net.UDPAddr), "ua-b": sipB.LocalAddr().(*net.UDPAddr)}
	c := scriptedCall{newFakeProxy(t, uas, refuse),
		t.TempDir(), t.TempDir(), make(chan error, 1), make(chan error, 1), cancel, nil, nil, sipA.LocalAddr().(*net.UDPAddr)}
	callerCtx, stopCaller := context.WithCancel(ctx)
	calleeCtx, stopCallee := context.WithCancel(ctx)
	c.stopCaller, c.stopCallee = stopCaller, stopCallee
	caller := Call{User: "ua-a", Proxy: c.proxy.addr().AddrPort(), Play: playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: 60}, Steps: steps}
	callee := Call{User: "ua-b", Proxy: c.proxy.addr().AddrPort(), Play: playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 60}, Steps: calleeSteps}
	go func() { c.doneB <- callee.run(calleeCtx, sipB, rtpB, c.outB) }()
	go func() { c.doneA <- caller.run(callerCtx, sipA, rtpA, c.outA) }()
	return c
}

// wait returns the result of run in each UA, or fails after 30 s.
func (c scriptedCall) wait(t *testing.T) (caller, callee error) {
	t.Helper()
	for _, done := range []chan error{c.doneA, c.doneB} {
		select {
		case err := <-done:
			caller, callee = callee, err
		case <-time.After(30 * time.Second):
			t.Fatal("a UA still runs after 30 s")
		}
	}
	return caller, callee
}

// A fakePeer is the proxy and the callee of a scripted caller, played by
// the test on its UA.
type fakePeer struct {
	UA
	caller *net.UDPAddr // its SIP address
	out    string
	done   chan error
	stop   context.CancelFunc
}

// startCaller runs a caller with steps and timer T1 t1 that sends its
// requests to a fakePeer.
func startCaller(t *testing.T, steps []Step, t1 time.Duration) *fakePeer {
	t.Helper()
	return startUA(t, Call{User: "ua-a", Steps: steps, t1: t1})
}

// startUA runs caller, which sends its requests to a fakePeer.
func startUA(t *testing.T, caller Call) *fakePeer {
	t.Helper()
	sip, rtp := listen(t), listen(t)
	ctx, stop := context.WithCancel(t.Context())
	p := &fakePeer{UA{listen(t), io.Discard}, sip.LocalAddr().(*net.UDPAddr), t.TempDir(), make(chan error, 1), stop}
	caller.Proxy = p.Conn.LocalAddr().(*net.UDPAddr).AddrPort()
	caller.Play = playfile.Spec{UA: caller.User, Freq: 643, Amplitude: 8192, Seconds: 60}
	go func() { p.done <- caller.run(ctx, sip, rtp, p.out) }()
	return p
}

// next returns the next message from the caller whose start line begins
// with start and whose CSeq is cseq.
func (p *fakePeer) next(t *testing.T, start, cseq string) Msg {
	t.Helper()
	m, _, err := p.Recv(30*time.Second, func(m Msg) bool { return strings.HasPrefix(m.Start, start) && m.Get("cseq") == cseq })
	if err != nil {
		t.Fatalf("no %q (%s) from the caller: %v", start, cseq, err)
	}
	return m
}

// answer sends status to the caller's request req, a 2xx to an INVITE
// with an inactive SDP, and returns it.
func (p *fakePeer) answer(t *testing.T, req Msg, status string) Msg {
	t.Helper()
	sdp := ""
	if strings.HasPrefix(req.Start, "INVITE ") && strings.HasPrefix(status, "2") {
		sdp, _ = (&sdpSession{ip: "127.0.0.1", id: "1"}).next(sdpMedia{"audio", 4000, []int{0}, "inactive"})
	}
	resp := Reply(req, status, "b", "<sip:ua-b@"+p.Conn.LocalAddr().String()+">", sdp)
	if err := p.Send(resp, p.caller); err != nil {
		t.Fatal(err)
	}
	return resp
}

// wait returns the result of the caller's run, or fails after 30 s.
func (p *fakePeer) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-p.done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the caller still runs after 30 s")
		return nil
	}
}

func TestInviteTimers(t *testing.T) {
	call := []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}}
	// A proxy that lost the INVITE gets it again by Timer A.
	p := startCaller(t, call, 20*time.Millisecond)
	inv := p.next(t, "INVITE ", "1 INVITE")
	if again := p.next(t, "INVITE ", "1 INVITE"); string(again.Bytes()) != string(inv.Bytes()) {
		t.Errorf("the INVITE again: %q, want %q", again.Bytes(), inv.Bytes())
	}
	p.answer(t, inv, "200 OK")
	p.next(t, "ACK ", "1 ACK")
	p.stop()
	p.answer(t, p.next(t, "BYE ", "2 BYE"), "200 OK")
	if err := p.wait(t); err != nil {
		t.Errorf("run = %v, want nil", err)
	}

	// Without any answer, Timer B ends the INVITE after 64*T1, which is not
	// the 408 of a proxy.
	call[0].Code = 408
	p = startCaller(t, call, 20*time.Millisecond)
	err := p.wait(t)
	if got := steps(t, p.out); err == nil || err.Error() != "0 of 1 steps met" || len(got) != 1 || got[0].Result != "no final response" ||
		got[0].End.Sub(got[0].Start) < 64*20*time.Millisecond {
		t.Errorf("run = %v, steps %+v; want 0 of 1 steps met and no final response after 1.28 s", err, got)
	}
}

func TestAckCopies(t *testing.T) {
	p := startCaller(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
		{ID: "hold", Action: "reinvite", Dir: "inactive"}, {ID: "resume", Action: "reinvite", Dir: "sendrecv"}}, 0)
	// with is m with header name set to v.
	with := func(m Msg, name, v string) Msg {
		m.Hdrs = append(slices.DeleteFunc(slices.Clone(m.Hdrs), func(h [2]string) bool { return h[0] == name }), [2]string{name, v})
		return m
	}
	inv := p.next(t, "INVITE ", "1 INVITE")
	// A 200 on another branch, before the call has a dialog, gets no ACK.
	if err := p.Send(with(Reply(inv, "200 OK", "x", "", ""), "via", "SIP/2.0/UDP "+p.caller.String()+";branch=z9hG4bKx"), p.caller); err != nil {
		t.Fatal(err)
	}
	ok := p.answer(t, inv, "200 OK")
	first := p.next(t, "ACK ", "1 ACK")
	// A copy of the 200 while the hold waits gets the same ACK again.
	hold := p.next(t, "INVITE ", "2 INVITE")
	if err := p.Send(ok, p.caller); err != nil {
		t.Fatal(err)
	}
	if again := p.next(t, "ACK ", "1 ACK"); string(again.Bytes()) != string(first.Bytes()) {
		t.Errorf("the 200 again during the hold acknowledged with %q, want %q", again.Bytes(), first.Bytes())
	}
	p.answer(t, hold, "200 OK")
	p.next(t, "ACK ", "2 ACK")
	resume := p.next(t, "INVITE ", "3 INVITE")
	refusal := p.answer(t, resume, "488 Not Acceptable Here")
	ack := p.next(t, "ACK ", "3 ACK")
	// The refused step ends the call, and a copy of the 488 comes while
	// the BYE waits, after messages that get no ACK: a 180, and a 488 of
	// another call or to an UPDATE.
	bye := p.next(t, "BYE ", "4 BYE")
	for _, m := range []Msg{Reply(resume, "180 Ringing", "b", "", ""), with(refusal, "call-id", "c2"), with(refusal, "cseq", "3 UPDATE"), refusal, ok} {
		if err := p.Send(m, p.caller); err != nil {
			t.Fatal(err)
		}
	}
	// nextAck returns the next ACK the caller sends, of any CSeq.
	nextAck := func() Msg {
		t.Helper()
		m, _, err := p.Recv(30*time.Second, Is("ACK", false))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if again := nextAck(); string(again.Bytes()) != string(ack.Bytes()) {
		t.Errorf("the 488 again acknowledged with %q, want %q", again.Bytes(), ack.Bytes())
	}
	// An ACK of a 2xx is a transaction of its own.
	if m := nextAck(); m.Get("cseq") != "1 ACK" || Branch(m) == Branch(ok) {
		t.Errorf("the 200 to the INVITE, sent last, acknowledged with %q, want CSeq 1 on a new branch", m.Bytes())
	}
	p.answer(t, bye, "200 OK")
	if err := p.wait(t); err == nil || err.Error() != "2 of 3 steps met" {
		t.Errorf("run = %v, want 2 of 3 steps met", err)
	}
	if m, _, err := p.Recv(10*time.Millisecond, Is("ACK", false)); err == nil {
		t.Errorf("the caller sent %s for a 200 on another branch, a 180, or a 488 of another call or to an UPDATE", m.Summary())
	}
}

func TestCallSteps(t *testing.T) {
	stop := filepath.Join(t.TempDir(), "stop")
	c := startCall(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", CallID: "call-7"},
		{ID: "end", File: stop, Timeout: time.Minute, Action: "bye"}}, nil, func(Msg) string { return "" })
	waitFor(t, "RTP at the caller", func() bool { return len(fileLines(t, filepath.Join(c.outA, "rtp-in.tsv"))) > 0 })
	// The caller sends its ACK again for a copy of the 200 only after its
	// first ACK, and the callee's RTP can come before that.
	waitFor(t, "first ACK", func() bool { return c.proxy.acks("1") > 0 })
	seen := c.proxy.seen()
	ok := seen[slices.IndexFunc(seen, func(m Msg) bool { return m.Start == "SIP/2.0 200 OK" })]
	acks := c.proxy.acks("1")
	if _, err := c.proxy.conn.WriteToUDP(ok.Bytes(), c.caller); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "ACK of the copy", func() bool { return c.proxy.acks("1") > acks })
	if err := os.WriteFile(stop, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Errorf("run = %v at the caller, %v at the callee; want nil", errA, errB)
	}
	got := steps(t, c.outA)
	if len(got) != 2 || got[0].ID != "call" || got[0].Result != "SIP/2.0 200 OK" || got[1].ID != "end" || got[1].Result != "SIP/2.0 200 OK" || got[1].Start.Before(got[0].End) {
		t.Errorf("steps.jsonl = %+v, want call, then end, each answered 200", got)
	}
	// The call step names the call; the INVITE is the first message the
	// proxy got.
	if id := c.proxy.seen()[0].Get("call-id"); id != "call-7" || len(got) != 2 || got[0].CallID != id || got[1].CallID != "" {
		t.Errorf("INVITE's Call-ID %s, steps.jsonl = %+v; want the script's call-7 on the call step only", id, got)
	}
}

// Both UAs send the codec of the last re-INVITE that was accepted.
func TestReinviteCodecChange(t *testing.T) {
	dir := t.TempDir()
	step := func(id, action string, payload, code int) Step {
		s := Step{ID: id, File: filepath.Join(dir, id), Timeout: time.Minute, Action: action, Payload: payload, Code: code}
		if action == "reinvite" {
			s.Dir = "sendrecv"
		}
		return s
	}
	c := startCall(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}, step("pcma", "reinvite", 8, 0),
		step("refused", "reinvite", 0, 488), step("pcmu", "reinvite", 0, 0), step("end", "bye", 0, 0)}, nil, func(m Msg) string {
		if strings.HasPrefix(m.Start, "INVITE ") && cseqNum(m) == "3" {
			return "488 Not Acceptable Here"
		}
		return ""
	})
	// come waits for a packet of payload type pt that each UA gets from now on.
	come := func(when, pt string) {
		t.Helper()
		for _, out := range []string{c.outA, c.outB} {
			in := filepath.Join(out, "rtp-in.tsv")
			n := len(fileLines(t, in))
			waitFor(t, "payload type "+pt+" "+when, func() bool {
				lines := fileLines(t, in)
				return len(lines) > n+5 && strings.Split(lines[len(lines)-1], "\t")[6] == pt
			})
		}
	}
	come("at the start", "0")
	for i, s := range []struct{ id, pt string }{{"pcma", "8"}, {"refused", "8"}, {"pcmu", "0"}} {
		if err := os.WriteFile(filepath.Join(dir, s.id), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the end of step "+s.id, func() bool { return len(steps(t, c.outA)) == i+2 })
		come("after "+s.id, s.pt)
	}
	if err := os.WriteFile(filepath.Join(dir, "end"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Errorf("run = %v at the caller, %v at the callee; want nil", errA, errB)
	}
}

func TestStepFails(t *testing.T) {
	busy := func(m Msg) string {
		if strings.HasPrefix(m.Start, "INVITE ") {
			return "486 Busy Here"
		}
		return ""
	}
	// In each case the callee never hears of a call, so it runs until stopped.
	for _, tc := range []struct {
		step   Step
		refuse func(Msg) string
		result string
		acks   int
	}{
		{Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}, busy, "SIP/2.0 486 Busy Here", 1},
		{Step{ID: "end", Action: "bye"}, busy, "no call", 0},
	} {
		c := startCall(t, []Step{tc.step}, nil, tc.refuse)
		select {
		case err := <-c.doneA:
			if got := steps(t, c.outA); err == nil || err.Error() != "0 of 1 steps met" || len(got) != 1 || got[0].Result != tc.result {
				t.Errorf("%s: run = %v, steps.jsonl %+v; want 0 of 1 steps met and the step's result %q", tc.step.ID, err, got, tc.result)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: the caller still runs after 30 s", tc.step.ID)
		}
		c.cancel()
		if err := <-c.doneB; err != nil {
			t.Errorf("%s: run of the callee = %v, want nil", tc.step.ID, err)
		}
		if n := c.proxy.acks("1"); n != tc.acks {
			t.Errorf("%s: %d ACKs, want %d", tc.step.ID, n, tc.acks)
		}
	}

	call := Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}
	never := filepath.Join(t.TempDir(), "never")
	// The callee ends the call while the caller waits for a step.
	hangUp := filepath.Join(t.TempDir(), "hang-up")
	c := startCall(t, []Step{call, {ID: "end", File: never, Timeout: time.Minute, Action: "bye"}},
		[]Step{{ID: "hang-up", File: hangUp, Timeout: time.Minute, Action: "bye"}}, func(Msg) string { return "" })
	waitFor(t, "RTP at the caller", func() bool { return len(fileLines(t, filepath.Join(c.outA, "rtp-in.tsv"))) > 0 })
	if err := os.WriteFile(hangUp, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	errA, errB := c.wait(t)
	if got := steps(t, c.outB); errA == nil || errB != nil || len(got) != 1 || got[0].Result != "SIP/2.0 200 OK" {
		t.Errorf("run = %v at the caller, %v at the callee, callee steps %+v; want the caller's step not met and the callee's BYE answered", errA, errB, got)
	}

	// The callee ends the call while the caller's re-INVITE goes unanswered.
	p := startCaller(t, []Step{call, {ID: "hold", Action: "reinvite", Dir: "inactive"}}, 0)
	inv := p.next(t, "INVITE ", "1 INVITE")
	d := uasDialog(inv, "b", "<sip:ua-b@"+p.Conn.LocalAddr().String()+">", "SIP/2.0/UDP "+p.Conn.LocalAddr().String())
	p.answer(t, inv, "200 OK")
	p.next(t, "INVITE ", "2 INVITE")
	if err := p.Send(d.request("BYE", "z9hG4bKb"), p.caller); err != nil {
		t.Fatal(err)
	}
	p.next(t, "SIP/2.0 200 ", "1 BYE")
	err := p.wait(t)
	if got := steps(t, p.out); err == nil || err.Error() != "1 of 2 steps met" || len(got) != 2 || got[1].Result != "ended by peer" {
		t.Errorf("run = %v, steps %+v; want 1 of 2 steps met and the hold ended by peer", err, got)
	}
	if m, _, err := p.Recv(10*time.Millisecond, Is("BYE", false)); err == nil {
		t.Errorf("the caller sent %s after the callee's BYE", m.Summary())
	}
}

// sentAt returns the send times of the lines of rtp-out.tsv in dir.
func sentAt(t *testing.T, dir string) []time.Time {
	t.Helper()
	var out []time.Time
	for _, l := range fileLines(t, filepath.Join(dir, "rtp-out.tsv")) {
		at, err := time.Parse(time.RFC3339Nano, strings.Split(l, "\t")[0])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, at)
	}
	return out
}

func TestHoldAndResume(t *testing.T) {
	files := t.TempDir()
	file := func(name string) string { return filepath.Join(files, name) }
	c := startCall(t, []Step{
		{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
		{ID: "hold", File: file("hold"), Timeout: time.Minute, Action: "reinvite", Dir: "inactive"},
		{ID: "resume", File: file("resume"), Timeout: time.Minute, Action: "reinvite", Dir: "sendrecv"},
		{ID: "end", File: file("stop"), Timeout: time.Minute, Action: "bye"},
	}, nil, func(Msg) string { return "" })
	touch := func(name string) {
		t.Helper()
		if err := os.WriteFile(file(name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// heard reports whether both UAs sent RTP after time at.
	heard := func(at time.Time) func() bool {
		return func() bool {
			a, b := sentAt(t, c.outA), sentAt(t, c.outB)
			return len(a) > 0 && len(b) > 0 && a[len(a)-1].After(at) && b[len(b)-1].After(at)
		}
	}
	waitFor(t, "media after the call", heard(time.Time{}))
	touch("hold")
	waitFor(t, "hold", func() bool { return len(steps(t, c.outA)) == 2 })
	time.Sleep(200 * time.Millisecond) //nolint:forbidigo // a hold with a length; nothing happens in it to wait for
	touch("resume")
	waitFor(t, "resume", func() bool { return len(steps(t, c.outA)) == 3 })
	waitFor(t, "media after the resume", heard(steps(t, c.outA)[2].End))
	touch("stop")
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Errorf("run = %v at the caller, %v at the callee; want nil", errA, errB)
	}

	got := steps(t, c.outA)
	for i, id := range []string{"call", "hold", "resume", "end"} {
		if len(got) != 4 || got[i].ID != id || got[i].Result != "SIP/2.0 200 OK" {
			t.Fatalf("steps.jsonl = %+v, want call, hold, resume and end, each answered 200", got)
		}
	}
	// Each 2xx got the ACK of its INVITE's CSeq.
	for _, n := range []string{"1", "2", "3"} {
		if c.proxy.acks(n) == 0 {
			t.Errorf("no ACK with CSeq %s at the proxy", n)
		}
	}
	hold, resume := got[1], got[2]
	for _, dir := range []string{c.outA, c.outB} {
		for _, at := range sentAt(t, dir) {
			if at.After(hold.End) && at.Before(resume.Start) {
				t.Errorf("%s sent RTP at %v, during the hold from %v to %v", dir, at, hold.End, resume.Start)
			}
		}
	}
	// The offers and answers of the INVITEs, as the proxy saw them.
	var dirs []string
	for _, m := range c.proxy.seen() {
		for l := range strings.Lines(m.Body) {
			if l := strings.TrimSpace(l); cseqMethod(m) == "INVITE" && (l == "a=sendrecv" || l == "a=inactive") {
				dirs = append(dirs, strings.Fields(m.Start)[0]+" "+l)
			}
		}
	}
	want := "INVITE a=sendrecv,SIP/2.0 a=sendrecv,INVITE a=inactive,SIP/2.0 a=inactive,INVITE a=sendrecv,SIP/2.0 a=sendrecv"
	if strings.Join(dirs, ",") != want {
		t.Errorf("SDP directions %q, want %q", dirs, want)
	}
}

func TestInviteRefused(t *testing.T) {
	call := Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Code: 486}
	for _, tc := range []struct{ status, want string }{
		{"486 Busy Here", ""},
		{"487 Request Terminated", "0 of 1 steps met"},
		{"200 OK", "0 of 1 steps met"},
	} {
		p := startCaller(t, []Step{call}, 0)
		inv := p.next(t, "INVITE ", "1 INVITE")
		p.answer(t, inv, "180 Ringing")
		p.answer(t, inv, tc.status)
		p.next(t, "ACK ", "1 ACK")
		if tc.status == "200 OK" {
			p.answer(t, p.next(t, "BYE ", "2 BYE"), "200 OK")
		}
		got := ""
		if err := p.wait(t); err != nil {
			got = err.Error()
		}
		if s := steps(t, p.out); got != tc.want || len(s) != 1 || s[0].Result != "SIP/2.0 "+tc.status {
			t.Errorf("INVITE answered %s: run = %q, steps %+v; want %q and that result", tc.status, got, s, tc.want)
		}
	}
}

// The callee sends its refusal again until the ACK, and ends without one
// at Timer H.
func TestRejectUntilAck(t *testing.T) {
	for _, acked := range []bool{true, false} {
		a, sip, rtpB, out := UA{listen(t), io.Discard}, listen(t), listen(t), t.TempDir()
		callee := Call{User: "ua-b", Play: playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 60},
			Steps: []Step{{ID: "busy", Action: "reject", Code: 486}}, t1: 20 * time.Millisecond}
		done := make(chan error, 1)
		go func() { done <- callee.run(t.Context(), sip, rtpB, out) }()
		b := sip.LocalAddr().(*net.UDPAddr)
		inv := firstInvite{user: "ua-a", addr: a.Conn.LocalAddr().(*net.UDPAddr).AddrPort(), to: "sip:ua-b@127.0.0.1", proxy: b.AddrPort(),
			callID: "c1", tag: "1", branch: "z9hG4bKi", cseq: 1, sdp: SDP("127.0.0.1")}.msg()
		if err := a.Send(inv, b); err != nil {
			t.Fatal(err)
		}
		var got Msg
		for i := range 3 {
			var err error
			if got, _, err = a.Recv(10*time.Second, Is("INVITE", true)); err != nil || got.Start != "SIP/2.0 486 Busy Here" {
				t.Fatalf("copy %d of the 486: got %q, %v", i+1, got.Start, err)
			}
		}
		if acked {
			if err := a.Send(sameTxn(inv, "ACK", got.Get("to")), b); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case err := <-done:
			if s := steps(t, out); err != nil || len(s) != 1 || s[0].Result != "SIP/2.0 486 Busy Here" {
				t.Errorf("ACK sent %t: run = %v, steps %+v; want the reject step met", acked, err, s)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("ACK sent %t: the callee did not end", acked)
		}
	}
}

func TestRejectStep(t *testing.T) {
	reject := []Step{{ID: "busy", Action: "reject", Code: 486, Delay: 300 * time.Millisecond}}
	to := Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Code: 486}
	c := startCall(t, []Step{to}, reject, func(Msg) string { return "" })
	errA, errB := c.wait(t)
	a, b := steps(t, c.outA), steps(t, c.outB)
	if errA != nil || errB != nil || len(a) != 1 || len(b) != 1 || a[0].Result != "SIP/2.0 486 Busy Here" || b[0].Result != "SIP/2.0 486 Busy Here" {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v and %+v; want both met by the 486", errA, errB, a, b)
	}
	log := strings.Join(fileLines(t, filepath.Join(c.outB, "sip.log")), "\n")
	if ring, busy, ack := strings.Index(log, "180 Ringing"), strings.Index(log, "486 Busy Here"), strings.Index(log, "recv ACK "); ring < 0 || busy < ring || ack < busy {
		t.Errorf("the callee's sip.log\n%s\nwant a 180, the 486 and its ACK", log)
	}
	if len(a) == 1 && a[0].End.Sub(a[0].Start) < reject[0].Delay {
		t.Errorf("refused after %v, want at least %v", a[0].End.Sub(a[0].Start), reject[0].Delay)
	}

	// A CANCEL before the refusal ends the call, and fails the step.
	reject[0].Delay = time.Minute
	to.Code, to.Cancel = 487, "ringing"
	c = startCall(t, []Step{to}, reject, func(Msg) string { return "" })
	errA, errB = c.wait(t)
	if b := steps(t, c.outB); errA != nil || errB == nil || len(b) != 1 || b[0].Result != "canceled" {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v; want the reject step canceled", errA, errB, b)
	}

	// So does a stop, with a 480.
	to.Code, to.Cancel = 480, ""
	c = startCall(t, []Step{to}, reject, func(Msg) string { return "" })
	waitFor(t, "the 180 at the caller", func() bool {
		return strings.Contains(strings.Join(fileLines(t, filepath.Join(c.outA, "sip.log")), "\n"), "180 Ringing")
	})
	c.stopCallee()
	errA, errB = c.wait(t)
	if b := steps(t, c.outB); errA != nil || errB == nil || len(b) != 1 || b[0].Result != "stopped" {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v; want the reject step stopped", errA, errB, b)
	}
}

func TestRingStep(t *testing.T) {
	c := startCall(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Code: 487, Cancel: "ringing"}},
		[]Step{{ID: "ring", Action: "ring"}}, func(Msg) string { return "" })
	errA, errB := c.wait(t)
	a, b := steps(t, c.outA), steps(t, c.outB)
	if errA != nil || errB != nil || len(a) != 1 || len(b) != 1 || a[0].Result != "SIP/2.0 487 Request Terminated" || b[0].Result != "canceled" {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v and %+v; want the call canceled as it rang", errA, errB, a, b)
	}
}

func TestSilentStep(t *testing.T) {
	c := startCall(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}},
		[]Step{{ID: "none", Action: "silent", Delay: 700 * time.Millisecond}}, func(Msg) string { return "" })
	select {
	case err := <-c.doneB:
		if got := steps(t, c.outB); err != nil || len(got) != 1 || got[0].Result != "silent" || got[0].End.Sub(got[0].Start) < 700*time.Millisecond {
			t.Errorf("run = %v, steps %+v; want the silent step met after 700 ms", err, got)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the callee still runs after 30 s")
	}
	log := strings.Join(fileLines(t, filepath.Join(c.outB, "sip.log")), "\n")
	if !strings.Contains(log, " recv INVITE ") || strings.Contains(log, " send ") {
		t.Errorf("the callee's sip.log\n%s\nwant the INVITE and no answer", log)
	}
	c.stopCaller()
}

// recvConn is a UDP socket that counts the calls of UA.Recv, each of which
// sets the deadline once.
type recvConn struct {
	*net.UDPConn
	recvs atomic.Int32
}

func (c *recvConn) SetReadDeadline(t time.Time) error {
	c.recvs.Add(1)
	return c.UDPConn.SetReadDeadline(t)
}

// A UA stops receiving once its SIP socket is closed.
func TestRecvEndsWithSocket(t *testing.T) {
	sip := &recvConn{UDPConn: listen(t)}
	_ = sip.Close()
	c := Call{User: "ua-b", Play: playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 60},
		Steps: []Step{{ID: "none", Action: "silent", Delay: 100 * time.Millisecond}}}
	if err := c.run(t.Context(), sip, listen(t), t.TempDir()); err != nil {
		t.Error(err)
	}
	if n := sip.recvs.Load(); n != 1 {
		t.Errorf("the UA received %d times on a closed socket, want once", n)
	}
}

func TestCancelStep(t *testing.T) {
	p := startCaller(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Code: 487, Cancel: "ringing"}}, 0)
	inv := p.next(t, "INVITE ", "1 INVITE")
	p.answer(t, inv, "100 Trying")
	if m, _, err := p.Recv(300*time.Millisecond, Is("CANCEL", false)); err == nil {
		t.Errorf("the caller sent %s at the 100, want it at the 180", m.Summary())
	}
	p.answer(t, inv, "180 Ringing")
	c := p.next(t, "CANCEL ", "1 CANCEL")
	if Branch(c) != Branch(inv) {
		t.Errorf("the CANCEL has branch %s, want the INVITE's %s", Branch(c), Branch(inv))
	}
	p.answer(t, c, "200 OK")
	p.answer(t, inv, "487 Request Terminated")
	p.next(t, "ACK ", "1 ACK")
	if err, got := p.wait(t), steps(t, p.out); err != nil || len(got) != 1 || got[0].Result != "SIP/2.0 487 Request Terminated" {
		t.Errorf("run = %v, steps %+v; want the step met by the 487", err, got)
	}
}

// TestCancelCrossing200 has the 200 and the CANCEL cross in both orders.
func TestCancelCrossing200(t *testing.T) {
	call := Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Cancel: "ringing"}
	c := startCall(t, []Step{call, {ID: "end", Action: "bye"}}, []Step{{ID: "cross", Action: "cross"}}, func(Msg) string { return "" })
	errA, errB := c.wait(t)
	a, b := steps(t, c.outA), steps(t, c.outB)
	if errA != nil || errB != nil || len(a) != 2 || len(b) != 1 || a[0].Result != "SIP/2.0 200 OK" || b[0].Result != "SIP/2.0 200 OK" {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v and %+v; want the call answered", errA, errB, a, b)
	}
	var sent []string
	for _, l := range fileLines(t, filepath.Join(c.outB, "sip.log")) {
		if _, s, ok := strings.Cut(l, " send "); ok {
			sent = append(sent, s)
		}
	}
	sent = slices.Compact(sent) // a copy of the INVITE gets the 180 again
	if want := []string{"SIP/2.0 180 Ringing (1 INVITE)", "SIP/2.0 200 OK (1 INVITE)", "SIP/2.0 200 OK (1 CANCEL)"}; len(sent) < 3 || !slices.Equal(sent[:3], want) {
		t.Errorf("the callee sent %q, want %q first", sent, want)
	}

	call.Cancel = "answered"
	p := startCaller(t, []Step{call, {ID: "end", Action: "bye"}}, 0)
	inv := p.next(t, "INVITE ", "1 INVITE")
	p.answer(t, inv, "180 Ringing")
	p.answer(t, inv, "200 OK")
	m, _, err := p.Recv(30*time.Second, func(m Msg) bool { return !strings.HasPrefix(m.Start, "INVITE ") })
	if err != nil || !strings.HasPrefix(m.Start, "CANCEL ") || Branch(m) != Branch(inv) {
		t.Fatalf("after its 200 the caller sent %s, %v; want the INVITE's CANCEL", m.Summary(), err)
	}
	p.answer(t, m, "200 OK")
	p.next(t, "ACK ", "1 ACK")
	p.answer(t, p.next(t, "BYE ", "2 BYE"), "200 OK")
	if err, got := p.wait(t), steps(t, p.out); err != nil || len(got) != 2 {
		t.Errorf("run = %v, steps %+v; want both steps met", err, got)
	}
}

func TestCancelReinvite(t *testing.T) {
	const delay = 300 * time.Millisecond
	// The CANCEL of the first INVITE is over when the re-INVITE's begins.
	reinvite := []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Cancel: "answered"},
		{ID: "hold", Action: "reinvite", Dir: "sendonly", Code: 487, Cancel: "pending", Delay: delay}, {ID: "end", Action: "bye"}}
	p := startCaller(t, reinvite, 0)
	p.answer(t, p.next(t, "INVITE ", "1 INVITE"), "200 OK")
	p.answer(t, p.next(t, "CANCEL ", "1 CANCEL"), "200 OK")
	hold := p.next(t, "INVITE ", "2 INVITE")
	if m, _, err := p.Recv(2*delay, Is("CANCEL", false)); err == nil {
		t.Errorf("the caller sent %s before any response", m.Summary())
	}
	p.answer(t, hold, "100 Trying")
	c := p.next(t, "CANCEL ", "2 CANCEL")
	if Branch(c) != Branch(hold) {
		t.Errorf("the CANCEL has branch %s, want the re-INVITE's %s", Branch(c), Branch(hold))
	}
	p.answer(t, c, "200 OK")
	p.answer(t, hold, "487 Request Terminated")
	p.next(t, "ACK ", "2 ACK")
	p.answer(t, p.next(t, "BYE ", "3 BYE"), "200 OK")
	if err, got := p.wait(t), steps(t, p.out); err != nil || len(got) < 2 || got[1].Result != "SIP/2.0 487 Request Terminated" || got[1].End.Sub(got[1].Start) < delay {
		t.Errorf("run = %v, steps %+v; want the hold met by the 487 after %v", err, got, delay)
	}
}

func TestEarlyCancel(t *testing.T) {
	early := []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Code: 487, Cancel: "early"}}
	p := startCaller(t, early, 0)
	inv := p.next(t, "INVITE ", "1 INVITE")
	c := p.next(t, "CANCEL ", "1 CANCEL")
	if Branch(c) != Branch(inv) {
		t.Errorf("the CANCEL has branch %s, want the INVITE's %s", Branch(c), Branch(inv))
	}
	p.answer(t, c, "200 OK")
	p.answer(t, inv, "180 Ringing")
	p.answer(t, inv, "487 Request Terminated")
	p.next(t, "ACK ", "1 ACK")
	if err, got := p.wait(t), steps(t, p.out); err != nil || len(got) != 1 || got[0].Result != "SIP/2.0 487 Request Terminated" {
		t.Errorf("run = %v, steps %+v; want the step met by the 487", err, got)
	}

	// With a delay, the CANCEL waits for that and for nothing else.
	early[0].Delay = 300 * time.Millisecond
	at := time.Now()
	p = startCaller(t, early, 0)
	inv = p.next(t, "INVITE ", "1 INVITE")
	c = p.next(t, "CANCEL ", "1 CANCEL")
	if d := time.Since(at); d < early[0].Delay {
		t.Errorf("the CANCEL came after %v, want %v", d, early[0].Delay)
	}
	p.answer(t, c, "200 OK")
	if m, _, err := p.Recv(200*time.Millisecond, Is("CANCEL", false)); err == nil {
		t.Errorf("the caller sent %s again", m.Summary())
	}
	p.answer(t, inv, "487 Request Terminated")
	p.next(t, "ACK ", "1 ACK")
	if err := p.wait(t); err != nil {
		t.Errorf("run = %v, want the step met by the 487", err)
	}
	early[0].Delay = 0

	// Once a proxy refused that CANCEL, a stop cancels the INVITE again,
	// as it rings.
	p = startCaller(t, early, 0)
	inv = p.next(t, "INVITE ", "1 INVITE")
	p.answer(t, p.next(t, "CANCEL ", "1 CANCEL"), "481 Call/Transaction Does Not Exist")
	p.stop()
	p.answer(t, inv, "180 Ringing")
	p.answer(t, p.next(t, "CANCEL ", "1 CANCEL"), "200 OK")
	p.answer(t, inv, "487 Request Terminated")
	p.next(t, "ACK ", "1 ACK")
	if err, got := p.wait(t), steps(t, p.out); err == nil || len(got) != 1 || got[0].Result != "stopped" {
		t.Errorf("run = %v, steps %+v; want the step stopped", err, got)
	}
}

// An INVITE that rings and gets no final response after an early CANCEL
// ends by itself, and after a stop.
func TestEarlyCancelUnanswered(t *testing.T) {
	early := []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Code: 487, Cancel: "early"}}
	for _, answer := range []string{"200 OK", ""} {
		for stop, want := range map[bool]string{false: "no final response", true: "stopped"} {
			// With the delay, the 180 comes before the CANCEL.
			for _, early[0].Delay = range []time.Duration{0, 100 * time.Millisecond} {
				p := startCaller(t, early, 10*time.Millisecond)
				p.answer(t, p.next(t, "INVITE ", "1 INVITE"), "180 Ringing")
				c := p.next(t, "CANCEL ", "1 CANCEL")
				if answer != "" {
					p.answer(t, c, answer)
				}
				if stop {
					p.stop()
				}
				if err, got := p.wait(t), steps(t, p.out); err == nil || len(got) != 1 || got[0].Result != want {
					t.Errorf("delay %v, CANCEL answered %q, stop %t: run = %v, steps %+v; want %q", early[0].Delay, answer, stop, err, got, want)
				}
			}
		}
	}
}

func TestHangUp(t *testing.T) {
	call := Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}
	never := filepath.Join(t.TempDir(), "never")
	// A trigger that never comes fails its step, and a BYE ends the call
	// before the next step.
	c := startCall(t, []Step{call, {ID: "hold", File: never, Timeout: 100 * time.Millisecond, Action: "reinvite", Dir: "inactive"},
		{ID: "end", Action: "bye"}}, nil, func(Msg) string { return "" })
	errA, errB := c.wait(t)
	got := steps(t, c.outA)
	if errA == nil || errA.Error() != "1 of 3 steps met" || errB != nil || len(got) != 2 || !strings.Contains(got[1].Result, "not there after 100ms") {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v; want 1 of 3 steps met, the second step's trigger failed and the call ended", errA, errB, got)
	}

	// A stopped caller ends its call.
	c = startCall(t, []Step{call}, nil, func(Msg) string { return "" })
	waitFor(t, "the call's 200 at the caller", func() bool { return len(steps(t, c.outA)) == 1 })
	c.stopCaller()
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Errorf("run = %v at the stopped caller, %v at the callee; want nil", errA, errB)
	}

	// A caller stopped while its re-INVITE waits acknowledges the 200 that
	// comes after its BYE.
	p := startCaller(t, []Step{call, {ID: "hold", Action: "reinvite", Dir: "inactive"}}, 0)
	p.answer(t, p.next(t, "INVITE ", "1 INVITE"), "200 OK")
	hold := p.next(t, "INVITE ", "2 INVITE")
	p.stop()
	bye := p.next(t, "BYE ", "3 BYE")
	p.answer(t, hold, "200 OK")
	p.next(t, "ACK ", "2 ACK")
	p.answer(t, bye, "200 OK")
	if err := p.wait(t); err == nil || err.Error() != "1 of 2 steps met" {
		t.Errorf("run = %v, want 1 of 2 steps met", err)
	}

	// A caller stopped during its own BYE waits for that BYE's answer.
	p = startCaller(t, []Step{call, {ID: "end", Action: "bye"}}, 0)
	p.answer(t, p.next(t, "INVITE ", "1 INVITE"), "200 OK")
	bye = p.next(t, "BYE ", "2 BYE")
	p.stop()
	// The next BYE is the first one again, by Timer E.
	if again, _, err := p.Recv(30*time.Second, Is("BYE", false)); err != nil || string(again.Bytes()) != string(bye.Bytes()) {
		t.Errorf("BYE after the stop: %q, %v; want %q again", again.Bytes(), err, bye.Bytes())
	}
	p.answer(t, bye, "200 OK")
	err := p.wait(t)
	if got := steps(t, p.out); err != nil || len(got) != 2 || got[1].Result != "SIP/2.0 200 OK" {
		t.Errorf("run = %v, steps %+v; want the end step answered 200", err, got)
	}
	if m, _, err := p.Recv(10*time.Millisecond, func(m Msg) bool { return Is("BYE", false)(m) && m.Get("cseq") != "2 BYE" }); err == nil {
		t.Errorf("the caller sent %s after its BYE's 200", m.Summary())
	}

	// stopped checks that the caller p, stopped during its call step, ended.
	stopped := func(p *fakePeer) {
		t.Helper()
		err := p.wait(t)
		if got := steps(t, p.out); err == nil || err.Error() != "0 of 1 steps met" || len(got) != 1 || got[0].Result != "stopped" {
			t.Errorf("run = %v, steps %+v; want 0 of 1 steps met, the call step stopped", err, got)
		}
	}
	// ring sends a 180 to inv, and then a response that p's caller ignores,
	// which it logs once it has taken the 180.
	ring := func(p *fakePeer, inv Msg) {
		t.Helper()
		p.answer(t, inv, "180 Ringing")
		opts := Reply(inv, "200 OK", "b", "", "")
		opts.Hdrs = append(slices.DeleteFunc(opts.Hdrs, func(h [2]string) bool { return h[0] == "cseq" }), [2]string{"cseq", "1 OPTIONS"})
		if err := p.Send(opts, p.caller); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the OPTIONS response in sip.log", func() bool {
			log, err := os.ReadFile(filepath.Join(p.out, "sip.log"))
			return err == nil && strings.Contains(string(log), "recv SIP/2.0 200 OK (1 OPTIONS)")
		})
	}
	// A caller stopped while its INVITE waits cancels it once it rings, and
	// ends with the 487.
	p = startCaller(t, []Step{call}, 0)
	inv := p.next(t, "INVITE ", "1 INVITE")
	p.stop()
	p.answer(t, inv, "180 Ringing")
	p.answer(t, p.next(t, "CANCEL ", "1 CANCEL"), "200 OK")
	p.answer(t, inv, "487 Request Terminated")
	p.next(t, "ACK ", "1 ACK")
	stopped(p)

	// A 200 that crosses the CANCEL gets its ACK and a BYE.
	p = startCaller(t, []Step{call}, 0)
	inv = p.next(t, "INVITE ", "1 INVITE")
	ring(p, inv)
	p.stop()
	p.next(t, "CANCEL ", "1 CANCEL")
	p.answer(t, inv, "200 OK")
	p.next(t, "ACK ", "1 ACK")
	p.answer(t, p.next(t, "BYE ", "2 BYE"), "200 OK")
	stopped(p)

	// Without a final response, the INVITE ends 64*T1 after the CANCEL,
	// which goes again by Timer E, also when a 180 follows the CANCEL.
	p = startCaller(t, []Step{call}, 20*time.Millisecond)
	inv = p.next(t, "INVITE ", "1 INVITE")
	ring(p, inv)
	p.stop()
	cancelMsg := p.next(t, "CANCEL ", "1 CANCEL")
	p.answer(t, inv, "180 Ringing")
	if again := p.next(t, "CANCEL ", "1 CANCEL"); string(again.Bytes()) != string(cancelMsg.Bytes()) {
		t.Errorf("the CANCEL again: %q, want %q", again.Bytes(), cancelMsg.Bytes())
	}
	stopped(p)

	// Without any answer there is nothing to cancel, and Timer B ends the
	// INVITE.
	p = startCaller(t, []Step{call}, 20*time.Millisecond)
	p.next(t, "INVITE ", "1 INVITE")
	p.stop()
	stopped(p)
	if m, _, err := p.Recv(10*time.Millisecond, Is("CANCEL", false)); err == nil {
		t.Errorf("the caller sent %s with no provisional response", m.Summary())
	}
}

// reinvites488 refuses every re-INVITE with 488, as Kamailio does one it
// cannot relay.
func reinvites488(m Msg) string {
	if strings.HasPrefix(m.Start, "INVITE ") && strings.Contains(m.Get("to"), ";tag=") {
		return "488 Not Acceptable Here"
	}
	return ""
}

func TestReinviteRefused(t *testing.T) {
	stop := filepath.Join(t.TempDir(), "stop")
	c := startCall(t, []Step{
		{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
		{ID: "refused-1", Action: "reinvite", Dir: "sendonly", Code: 488},
		{ID: "refused-2", Action: "reinvite", Dir: "sendonly", Code: 488},
		{ID: "end", File: stop, Timeout: time.Minute, Action: "bye"},
	}, nil, reinvites488)
	waitFor(t, "record of the second refusal", func() bool { return len(steps(t, c.outA)) == 3 })
	// The caller still sends after the refusals.
	waitFor(t, "RTP after the refusals", func() bool {
		at := sentAt(t, c.outA)
		return len(at) > 0 && at[len(at)-1].After(steps(t, c.outA)[2].End)
	})
	if err := os.WriteFile(stop, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Errorf("run = %v at the caller, %v at the callee; want nil", errA, errB)
	}
	got := steps(t, c.outA)
	for i, want := range []string{"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 200 OK"} {
		if len(got) != 4 || got[i].Result != want {
			t.Fatalf("steps.jsonl = %+v, want call, two refusals and end", got)
		}
	}
	var versions []uint64
	for _, m := range c.proxy.seen() {
		if s, err := sipmsg.ParseSDP([]byte(m.Body)); err == nil && strings.HasPrefix(m.Start, "INVITE ") && strings.Contains(m.Get("to"), ";tag=") {
			versions = append(versions, s.Version)
		}
	}
	if !slices.Equal(versions, []uint64{2, 3}) {
		t.Errorf("o= versions of the re-INVITEs %v, want [2 3]", versions)
	}
	for _, n := range []string{"2", "3"} {
		if c.proxy.acks(n) != 1 {
			t.Errorf("%d ACKs of the 488 to CSeq %s, want 1", c.proxy.acks(n), n)
		}
	}

	// A refusal with another code fails the step and ends the call.
	c = startCall(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
		{ID: "refused", Action: "reinvite", Dir: "sendonly", Code: 491}}, nil, reinvites488)
	errA, errB := c.wait(t)
	if got := steps(t, c.outA); errA == nil || errB != nil || len(got) != 2 || got[1].Result != "SIP/2.0 488 Not Acceptable Here" {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v; want the 488 for a 491 not met and the call ended", errA, errB, got)
	}
}

func TestRefuseReinvites(t *testing.T) {
	stop := filepath.Join(t.TempDir(), "stop")
	// The second refusal waits past Timer A, so a copy of its re-INVITE
	// comes first.
	c := startCall(t, []Step{
		{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
		{ID: "refused-488", Action: "reinvite", Dir: "sendonly", Code: 488},
		{ID: "refused-491", Action: "reinvite", Dir: "sendonly", Code: 491},
		{ID: "end", File: stop, Timeout: time.Minute, Action: "bye"},
	}, []Step{{ID: "refuse-488", Action: "refuse", Code: 488}, {ID: "refuse-491", Action: "refuse", Code: 491, Delay: 1200 * time.Millisecond}},
		func(Msg) string { return "" })
	waitFor(t, "record of the second refusal", func() bool { return len(steps(t, c.outA)) == 3 })
	// The callee still sends after the refusals.
	waitFor(t, "RTP after the refusals", func() bool {
		at := sentAt(t, c.outB)
		return len(at) > 0 && at[len(at)-1].After(steps(t, c.outA)[2].End)
	})
	if err := os.WriteFile(stop, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Errorf("run = %v at the caller, %v at the callee; want nil", errA, errB)
	}
	a, b := steps(t, c.outA), steps(t, c.outB)
	if len(a) != 4 || a[1].Result != "SIP/2.0 488 Not Acceptable Here" || a[2].Result != "SIP/2.0 491 Request Pending" ||
		len(b) != 2 || b[0].Result != a[1].Result || b[1].Result != a[2].Result {
		t.Fatalf("steps.jsonl = %+v at the caller, %+v at the callee; want the 488 and the 491 sent and met", a, b)
	}
	if d := a[2].End.Sub(a[2].Start); d < 1200*time.Millisecond {
		t.Errorf("the 491 came %v after its re-INVITE, want at least 1.2 s", d)
	}
	var invites int
	for _, m := range c.proxy.seen() {
		switch {
		case m.Get("cseq") != "3 INVITE":
		case strings.HasPrefix(m.Start, "INVITE "):
			invites++
		case m.Start != "SIP/2.0 491 Request Pending":
			t.Errorf("re-INVITE answered %q, want only 491", m.Start)
		}
	}
	if invites < 2 {
		t.Errorf("%d copies of the second re-INVITE, want one sent again by Timer A", invites)
	}
}

func TestRefuseStepNotStarted(t *testing.T) {
	// The refuse step waits for a file that never comes, so the re-INVITE
	// gets a 200.
	c := startCall(t, []Step{
		{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
		{ID: "accepted", Action: "reinvite", Dir: "sendonly"},
		{ID: "end", Action: "bye"},
	}, []Step{{ID: "refuse", File: filepath.Join(t.TempDir(), "missing"), Timeout: time.Minute, Action: "refuse", Code: 488}},
		func(Msg) string { return "" })
	errA, errB := c.wait(t)
	if a := steps(t, c.outA); errA != nil || errB == nil || len(a) != 3 || a[1].Result != "SIP/2.0 200 OK" {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v; want the re-INVITE answered 200 and the refuse step unmet", errA, errB, a)
	}
}

// refusingCallee runs a callee whose refuse step holds a 488 for a
// second, and sends it a call, with a CANCEL crossing its 200 if crossing,
// and a re-INVITE re. It returns the caller's next and send, re, and the
// callee's out dir, stop and result.
func refusingCallee(t *testing.T, code int, crossing bool) (next func(func(Msg) bool) Msg, send func(Msg), re Msg, out string, stop context.CancelFunc, done chan error) {
	a, sip, rtpB, out := UA{listen(t), io.Discard}, listen(t), listen(t), t.TempDir()
	callee := Call{User: "ua-b", Proxy: a.Conn.LocalAddr().(*net.UDPAddr).AddrPort(), Play: playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 60},
		Steps: []Step{{ID: "refuse", Action: "refuse", Code: code}}}
	if code != 487 {
		callee.Steps[0].Delay = time.Second
	}
	ctx, stop := context.WithCancel(t.Context())
	done = make(chan error, 1)
	go func() { done <- callee.run(ctx, sip, rtpB, out) }()
	b := sip.LocalAddr().(*net.UDPAddr)
	next = func(want func(Msg) bool) Msg {
		t.Helper()
		m, _, err := a.Recv(30*time.Second, want)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	send = func(m Msg) {
		t.Helper()
		if err := a.Send(m, b); err != nil {
			t.Fatal(err)
		}
	}
	inv := firstInvite{user: "ua-a", addr: a.Conn.LocalAddr().(*net.UDPAddr).AddrPort(), to: "sip:ua-b@127.0.0.1", proxy: b.AddrPort(),
		callID: "c1", tag: "1", branch: "z9hG4bKi", cseq: 1, sdp: SDP("127.0.0.1")}.msg()
	send(inv)
	d := uacDialog(inv, next(Is("INVITE", true)))
	if crossing {
		send(cancel(inv))
		if got := next(Is("CANCEL", true)); got.Start != "SIP/2.0 200 OK" {
			t.Errorf("CANCEL crossing the 200 answered %q, want 200", got.Start)
		}
	}
	send(d.ack(1, "z9hG4bKa"))
	re = d.request("INVITE", "z9hG4bKr")
	re.Body = SDP("127.0.0.1")
	send(re)
	// The callee ignores an OPTIONS, and logs it once it has taken the re-INVITE.
	send(d.request("OPTIONS", "z9hG4bKo"))
	waitFor(t, "OPTIONS at the callee", func() bool {
		return strings.Contains(strings.Join(fileLines(t, filepath.Join(out, "sip.log")), "\n"), "(3 OPTIONS)")
	})
	return next, send, re, out, stop, done
}

func TestRefusalAfterStop(t *testing.T) {
	next, send, _, out, stop, done := refusingCallee(t, 488, false)
	stop()
	// The callee's BYE waits for its answer while the refusal is held,
	// and after it: Timer E sends the BYE again.
	next(Is("BYE", false))
	if got := next(Is("INVITE", true)); got.Start != "SIP/2.0 488 Not Acceptable Here" {
		t.Errorf("re-INVITE answered %q after the stop, want the held 488", got.Start)
	}
	send(Reply(next(Is("BYE", false)), "200 OK", "", "", ""))
	err := <-done
	if got := steps(t, out); err == nil || len(got) != 1 || got[0].Result != "stopped" {
		t.Errorf("run = %v, steps %+v; want the refuse step stopped", err, got)
	}
}

// A re-INVITE that the callee takes after its BYE gets 481.
func TestReinviteAfterStop(t *testing.T) {
	next, send, re, _, stop, done := refusingCallee(t, 488, false)
	stop()
	bye := next(Is("BYE", false))
	next(Is("INVITE", true)) // the held 488
	late := Msg{Start: re.Start, Hdrs: slices.Clone(re.Hdrs), Body: re.Body}
	for i, h := range late.Hdrs {
		switch h[0] {
		case "via":
			late.Hdrs[i][1] = strings.Replace(h[1], "z9hG4bKr", "z9hG4bKl", 1)
		case "cseq":
			late.Hdrs[i][1] = "4 INVITE"
		}
	}
	for range 2 { // the second is a copy
		send(late)
		if got := next(func(m Msg) bool { return Is("INVITE", true)(m) && cseqNum(m) == "4" }); got.Start != "SIP/2.0 481 Call/Transaction Does Not Exist" {
			t.Errorf("re-INVITE after the BYE answered %q, want 481", got.Start)
		}
	}
	send(Reply(bye, "200 OK", "", "", ""))
	if err := <-done; err == nil {
		t.Error("run = nil, want an error for the stopped refuse step")
	}
}

// A CANCEL that crosses the 200 leaves the refuse step running.
func TestCancelCrossingAnswer(t *testing.T) {
	next, send, re, out, stop, done := refusingCallee(t, 488, true)
	got := next(Is("INVITE", true))
	if got.Start != "SIP/2.0 488 Not Acceptable Here" {
		t.Errorf("re-INVITE answered %q, want the 488", got.Start)
	}
	send(sameTxn(re, "ACK", got.Get("to")))
	stop()
	send(Reply(next(Is("BYE", false)), "200 OK", "", "", ""))
	if err, got := <-done, steps(t, out); err != nil || len(got) != 1 || got[0].Result != "SIP/2.0 488 Not Acceptable Here" {
		t.Errorf("run = %v, steps %+v; want the refuse step met", err, got)
	}
}

func TestCancelHeldRefusal(t *testing.T) {
	next, send, re, out, stop, done := refusingCallee(t, 488, false)
	defer stop()
	at := time.Now()
	send(cancel(re))
	if got := next(Is("CANCEL", true)); got.Start != "SIP/2.0 200 OK" {
		t.Errorf("CANCEL answered %q, want 200", got.Start)
	}
	got := next(Is("INVITE", true))
	if got.Start != "SIP/2.0 487 Request Terminated" {
		t.Errorf("re-INVITE answered %q after its CANCEL, want 487", got.Start)
	}
	send(sameTxn(re, "ACK", got.Get("to")))
	// A copy of the failed step's BYE, from after the held 488's time.
	bye := next(func(m Msg) bool { return Is("BYE", false)(m) && time.Since(at) > 1200*time.Millisecond })
	send(Reply(bye, "200 OK", "", "", ""))
	err := <-done
	if got := steps(t, out); err == nil || len(got) != 1 || got[0].Result != "canceled" {
		t.Errorf("run = %v, steps %+v; want the refuse step canceled", err, got)
	}
	var answers []string
	for _, l := range fileLines(t, filepath.Join(out, "sip.log")) {
		if _, s, _ := strings.Cut(l, " send "); strings.HasSuffix(s, "(2 INVITE)") || s == " ()" {
			answers = append(answers, s)
		}
	}
	if !slices.Equal(answers, []string{"SIP/2.0 487 Request Terminated (2 INVITE)"}) {
		t.Errorf("the callee sent %q to the re-INVITE, want only the 487", answers)
	}
}

func TestHoldUntilCancel(t *testing.T) {
	next, send, re, out, stop, done := refusingCallee(t, 487, false)
	next(func(m Msg) bool { return m.Start == "SIP/2.0 100 Trying" && m.Get("cseq") == "2 INVITE" })
	send(cancel(re))
	if got := next(Is("CANCEL", true)); got.Start != "SIP/2.0 200 OK" {
		t.Errorf("CANCEL answered %q, want 200", got.Start)
	}
	got := next(Is("INVITE", true))
	if got.Start != "SIP/2.0 487 Request Terminated" {
		t.Errorf("re-INVITE answered %q, want 487", got.Start)
	}
	send(sameTxn(re, "ACK", got.Get("to")))
	stop()
	send(Reply(next(Is("BYE", false)), "200 OK", "", "", ""))
	if err, got := <-done, steps(t, out); err != nil || len(got) != 1 || got[0].Result != "canceled" {
		t.Errorf("run = %v, steps %+v; want the refuse step met by the CANCEL", err, got)
	}
}

func TestAnswerStep(t *testing.T) {
	const calleeT1 = 20 * time.Millisecond
	// start runs a callee whose answer step waits for a file, and returns
	// the caller's UA, the callee's address, its out dir, the file and its
	// stop and result.
	start := func() (UA, *net.UDPAddr, string, string, context.CancelFunc, chan error) {
		a, sip, rtp, out := UA{listen(t), io.Discard}, listen(t), listen(t), t.TempDir()
		file := filepath.Join(t.TempDir(), "answer")
		callee := Call{User: "ua-b", Proxy: a.Conn.LocalAddr().(*net.UDPAddr).AddrPort(), Play: playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 60},
			Steps: []Step{{ID: "answer", File: file, Timeout: 30 * time.Second, Action: "answer"}}, t1: calleeT1}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- callee.run(ctx, sip, rtp, out) }()
		return a, sip.LocalAddr().(*net.UDPAddr), out, file, stop, done
	}
	invite := func(a UA, b *net.UDPAddr) Msg {
		t.Helper()
		inv := firstInvite{user: "ua-a", addr: a.Conn.LocalAddr().(*net.UDPAddr).AddrPort(), to: "sip:ua-b@127.0.0.1", proxy: b.AddrPort(),
			callID: "c1", tag: "1", branch: "z9hG4bKi", cseq: 1, sdp: SDP("127.0.0.1")}.msg()
		if err := a.Send(inv, b); err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.Recv(30*time.Second, func(m Msg) bool { return strings.HasPrefix(m.Start, "SIP/2.0 180 ") }); err != nil {
			t.Fatalf("no 180: %v", err)
		}
		return inv
	}

	// The 200 waits for the file.
	a, b, out, file, stop, done := start()
	inv := invite(a, b)
	if m, _, err := a.Recv(300*time.Millisecond, Is("INVITE", true)); err == nil {
		t.Errorf("got %q before the answer step's file", m.Start)
	}
	if n := lineCount(t, filepath.Join(out, "rtp-out.tsv")); n > 0 {
		t.Errorf("%d RTP packets sent before the answer step's file", n)
	}
	at := time.Now()
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ok, _, err := a.Recv(30*time.Second, Is("INVITE", true))
	if err != nil || ok.Start != "SIP/2.0 200 OK" || ok.Body == "" {
		t.Fatalf("after the file: %q with SDP %q, %v; want a 200 with SDP", ok.Start, ok.Body, err)
	}
	d := uacDialog(inv, ok)
	if err := a.Send(d.ack(1, "z9hG4bKa"), b); err != nil {
		t.Fatal(err)
	}
	// A CANCEL that crosses the 200 changes nothing; 64*T1 after the 200
	// the transaction has ended.
	var answers []string
	waitFor(t, "a 481 to a CANCEL after the 200", func() bool {
		if err := a.Send(cancel(inv), b); err != nil {
			t.Fatal(err)
		}
		m, _, err := a.Recv(30*time.Second, Is("CANCEL", true))
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, m.Start)
		return m.Start == "SIP/2.0 481 Call/Transaction Does Not Exist"
	})
	if answers[0] != "SIP/2.0 200 OK" || time.Since(at) < 64*calleeT1 {
		t.Errorf("CANCELs after the 200 answered %q, the last %v after the file; want a 200 first, and a 481 only after %v", answers, time.Since(at), 64*calleeT1)
	}
	// The media starts with the 200, and a re-INVITE gets its 200 at once.
	waitFor(t, "RTP from the callee", func() bool { return lineCount(t, filepath.Join(out, "rtp-out.tsv")) > 0 })
	re := d.request("INVITE", "z9hG4bKr")
	re.Body = SDP("127.0.0.1")
	if err := a.Send(re, b); err != nil {
		t.Fatal(err)
	}
	if m, _, err := a.Recv(30*time.Second, Is("INVITE", true)); err != nil || m.Start != "SIP/2.0 200 OK" || m.Get("cseq") != "2 INVITE" {
		t.Errorf("re-INVITE answered %q (%s), %v; want a 200", m.Start, m.Get("cseq"), err)
	}
	if err := a.Send(d.ack(2, "z9hG4bKa2"), b); err != nil {
		t.Fatal(err)
	}
	stop()
	bye, _, err := a.Recv(30*time.Second, Is("BYE", false))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Send(Reply(bye, "200 OK", "", "", ""), b); err != nil {
		t.Fatal(err)
	}
	if err, got := <-done, steps(t, out); err != nil || len(got) != 1 || got[0].Result != "SIP/2.0 200 OK" || got[0].Start.Before(at) {
		t.Errorf("run = %v, steps %+v; want the answer step met after %v", err, got, at)
	}

	// A stop before the file refuses the INVITE.
	a, b, out, _, stop, done = start()
	invite(a, b)
	stop()
	if m, _, err := a.Recv(30*time.Second, Is("INVITE", true)); err != nil || m.Start != "SIP/2.0 480 Temporarily Unavailable" {
		t.Errorf("after the stop: %q, %v; want a 480", m.Start, err)
	}
	if err, got := <-done, steps(t, out); err == nil || err.Error() != "0 of 1 steps met" || len(got) != 0 {
		t.Errorf("run = %v, steps %+v; want 0 of 1 steps met, none begun", err, got)
	}

	// A CANCEL of the ringing INVITE gets a 200, and the INVITE a 487; one
	// of another transaction gets a 481.
	a, b, out, _, stop, done = start()
	defer stop()
	inv = invite(a, b)
	for _, c := range []struct {
		branch, want string
	}{{"z9hG4bKx", "SIP/2.0 481 Call/Transaction Does Not Exist"}, {"z9hG4bKi", "SIP/2.0 200 OK"}} {
		m := cancel(inv)
		m.Hdrs = append(slices.DeleteFunc(m.Hdrs, func(h [2]string) bool { return h[0] == "via" }), [2]string{"via", "SIP/2.0/UDP " + a.Conn.LocalAddr().String() + ";branch=" + c.branch})
		if err := a.Send(m, b); err != nil {
			t.Fatal(err)
		}
		if got, _, err := a.Recv(30*time.Second, Is("CANCEL", true)); err != nil || got.Start != c.want {
			t.Errorf("CANCEL on branch %s answered %q, %v; want %q", c.branch, got.Start, err, c.want)
		}
	}
	if m, _, err := a.Recv(30*time.Second, Is("INVITE", true)); err != nil || m.Start != "SIP/2.0 487 Request Terminated" {
		t.Errorf("after the CANCEL: %q, %v; want a 487", m.Start, err)
	}
	if err, got := <-done, steps(t, out); err == nil || err.Error() != "0 of 1 steps met" || len(got) != 0 {
		t.Errorf("run = %v, steps %+v; want 0 of 1 steps met, none begun", err, got)
	}
}

func TestAnswerDelay(t *testing.T) {
	const delay = 500 * time.Millisecond
	c := startCall(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}, {ID: "end", Action: "bye"}},
		[]Step{{ID: "answer", Action: "answer", Delay: delay}}, func(Msg) string { return "" })
	errA, errB := c.wait(t)
	a, b := steps(t, c.outA), steps(t, c.outB)
	if errA != nil || errB != nil || len(a) != 2 || len(b) != 1 || b[0].Result != "SIP/2.0 200 OK" {
		t.Fatalf("run = %v at the caller, %v at the callee, steps %+v and %+v; want the call answered", errA, errB, a, b)
	}
	if d := a[0].End.Sub(a[0].Start); d < delay {
		t.Errorf("answered after %v, want at least %v", d, delay)
	}
}

// A bye with a delay goes out that long after the step before it, and
// does not hold up a call that the callee ended.
func TestByeDelay(t *testing.T) {
	const delay = 300 * time.Millisecond
	call := Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}
	c := startCall(t, []Step{call, {ID: "end", Action: "bye", Delay: delay}}, nil, func(Msg) string { return "" })
	errA, errB := c.wait(t)
	if s := steps(t, c.outA); errA != nil || errB != nil || len(s) != 2 || s[1].Start.Sub(s[0].End) < delay {
		t.Errorf("run = %v at the caller, %v at the callee, steps %+v; want the bye %v after the call's answer", errA, errB, s, delay)
	}
	c = startCall(t, []Step{call, {ID: "end", Action: "bye", Delay: time.Minute}},
		[]Step{{ID: "answer", Action: "answer"}, {ID: "end", Action: "bye"}}, func(Msg) string { return "" })
	if errA, _ := c.wait(t); errA == nil || len(steps(t, c.outA)) != 1 {
		t.Errorf("run = %v at the caller, steps %+v; want its bye step not met", errA, steps(t, c.outA))
	}
}

// An answerbye step holds the 200 to the caller's BYE until its file
// exists. Without the file in time the step is not met, but the BYE gets
// its 200.
func TestAnswerByeStep(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		met     bool
	}{{time.Minute, true}, {300 * time.Millisecond, false}} {
		file := filepath.Join(t.TempDir(), "bye")
		c := startCall(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}, {ID: "end", Action: "bye"}},
			[]Step{{ID: "bye", Action: "answerbye", File: file, Timeout: tc.timeout}}, func(Msg) string { return "" })
		var at time.Time
		if tc.met {
			// A copy of the BYE comes too, 500 ms after the first.
			waitFor(t, "second BYE", func() bool {
				return len(slices.DeleteFunc(c.proxy.seen(), func(m Msg) bool { return !strings.HasPrefix(m.Start, "BYE ") })) > 1
			})
			at = time.Now()
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		errA, errB := c.wait(t)
		a, b := steps(t, c.outA), steps(t, c.outB)
		if errA != nil || len(a) != 2 || a[1].Result != "SIP/2.0 200 OK" || a[1].End.Before(at) {
			t.Errorf("timeout %v: caller %v, steps %+v; want the 200 to its BYE after the file at %v", tc.timeout, errA, a, at)
		}
		if (errB == nil) != tc.met || len(b) != 1 || (b[0].Result == "200 OK") != tc.met {
			t.Errorf("timeout %v: callee %v, steps %+v; want its step met %t", tc.timeout, errB, b, tc.met)
		}
	}
}

// An invite with a delay goes out that long after the UA's start, or after
// its trigger.
func TestInviteDelay(t *testing.T) {
	const delay = 300 * time.Millisecond
	file := filepath.Join(t.TempDir(), "go")
	for _, call := range []Step{
		{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Delay: delay},
		{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1", Delay: delay, File: file, Timeout: time.Minute},
	} {
		from := time.Now()
		if call.File != "" {
			time.AfterFunc(delay, func() { _ = os.WriteFile(file, nil, 0o600) })
			from = from.Add(delay)
		}
		c := startCall(t, []Step{call, {ID: "end", Action: "bye"}}, nil, func(Msg) string { return "" })
		errA, errB := c.wait(t)
		if s := steps(t, c.outA); errA != nil || errB != nil || len(s) != 2 || s[0].Start.Sub(from) < delay {
			t.Errorf("file %q: run = %v at the caller, %v at the callee, steps %+v; want the INVITE %v after %v", call.File, errA, errB, s, delay, from)
		}
	}
}

// An ack step holds the ACK of the 200 until its file exists, also from a
// copy of the 200. Without the file in time the step is not met, and the
// ACK goes out before the BYE that ends the call.
func TestAckStep(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		met     bool
	}{{time.Minute, true}, {300 * time.Millisecond, false}} {
		file := filepath.Join(t.TempDir(), "ack")
		p := startCaller(t, []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
			{ID: "ack", Action: "ack", File: file, Timeout: tc.timeout}, {ID: "end", Action: "bye"}}, 0)
		ok := p.answer(t, p.next(t, "INVITE ", "1 INVITE"), "200 OK")
		if tc.met {
			if err := p.Send(ok, p.caller); err != nil {
				t.Fatal(err)
			}
			if m, _, err := p.Recv(300*time.Millisecond, func(Msg) bool { return true }); err == nil {
				t.Errorf("the caller sent %s before the file", m.Summary())
			}
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		m, _, err := p.Recv(30*time.Second, func(Msg) bool { return true })
		if err != nil || !strings.HasPrefix(m.Start, "ACK ") || m.Get("cseq") != "1 ACK" {
			t.Fatalf("timeout %v: first message after the INVITE is %q, %v; want its ACK", tc.timeout, m.Start, err)
		}
		p.answer(t, p.next(t, "BYE ", "2 BYE"), "200 OK")
		err = p.wait(t)
		if got := steps(t, p.out); (err == nil) != tc.met || len(got) < 2 || (got[1].Result == "sent") != tc.met {
			t.Errorf("timeout %v: run = %v, steps %+v; want the ack step met %t", tc.timeout, err, got, tc.met)
		}
	}
}

func TestOfferCodecAndVideo(t *testing.T) {
	c := startCall(t, []Step{
		{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"},
		{ID: "pcma", Action: "reinvite", Dir: "sendrecv", Payload: 8, Code: 488},
		{ID: "video", Action: "reinvite", Dir: "sendrecv", Video: 4002, Code: 488},
		{ID: "end", Action: "bye"},
	}, nil, reinvites488)
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Errorf("run = %v at the caller, %v at the callee; want nil", errA, errB)
	}
	var port uint16
	var offers []string // the m-lines of each re-INVITE
	for _, m := range c.proxy.seen() {
		_, media, _ := strings.Cut(m.Body, "m=")
		switch {
		case !strings.HasPrefix(m.Start, "INVITE "):
		case !strings.Contains(m.Get("to"), ";tag="):
			s, _ := sipmsg.ParseSDP([]byte(m.Body))
			port = s.Audio.Port
		default:
			offers = append(offers, "m="+media)
		}
	}
	audio := fmt.Sprintf("m=audio %d RTP/AVP ", port)
	want := []string{audio + "8\r\na=rtpmap:8 PCMA/8000\r\na=sendrecv\r\n",
		audio + "0\r\na=rtpmap:0 PCMU/8000\r\na=sendrecv\r\nm=video 4002 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n"}
	if offers = slices.Compact(offers); !slices.Equal(offers, want) {
		t.Errorf("re-INVITE offers %q, want %q", offers, want)
	}
}
