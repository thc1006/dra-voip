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

package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// Endpoint answers one call to Extension from the SIP address Proxy and plays
// it Audio when a worker suggests the phrase. Without Session.Live it sends
// no audio.
type Endpoint struct {
	SIP, Media *net.UDPConn
	Proxy      netip.AddrPort
	Relays     []netip.Addr
	Low, High  uint16 // ports of each relay
	Extension  string
	Audio      [][]byte // 20 ms of PCMU each
	EvenAudio  [][]byte // in place of Audio in the even turns, or nil
	Worker     voice.Backend
	Recognize  Recognizer    // of the caller's command, or nil to reply at once
	Budget     time.Duration // for a worker's reply, and Recognize before it
	Ring       time.Duration // before the answer, for a caller that cancels
	Linger     time.Duration // after the call, to answer repeated requests
	Answered   string        // directory of the calls answered, or none
	Session    voice.Config
}

// Recognizer reports whether the PCM at 8 kHz, which the caller said, is the
// command to reply to.
type Recognizer func(ctx context.Context, pcm []int16) (bool, error)

type datagram struct {
	data []byte
	from netip.AddrPort
	err  error
}

const maxDatagram = 8192

// receive passes on what c gets until ctx ends or a read fails.
func receive(ctx context.Context, c *net.UDPConn, out chan<- datagram) {
	for {
		buf := make([]byte, maxDatagram+1)
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if n > maxDatagram {
			continue
		}
		select {
		case out <- datagram{buf[:n], from, err}:
		case <-ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}

func port(c *net.UDPConn) netip.AddrPort { return c.LocalAddr().(*net.UDPAddr).AddrPort() }

// call is the state of the one call.
type call struct {
	*Endpoint
	tag      string
	invite   request
	answer   []byte // the last response, or nil before the INVITE
	out      stream
	pickUpAt time.Time // while it rings
	answered time.Time // when the final response was first sent
	resend   time.Time
	wait     time.Duration // between the last answer and resend
	refused  bool          // by answer
	ended    bool

	session  *voice.Session // nil before the ACK
	attempts []*voice.Attempt
	waiting  bool // for the last attempt
	paused   bool // while the caller speaks
	caller   speech

	command     command
	recognizing sync.WaitGroup
	recognized  chan string // accepted, rejected or failed
	deadline    time.Time   // of the reply to the command
}

// Serve returns nil once the caller hung up or canceled, or took the refusal of
// a call in Answered. It sends no BYE of its own.
func (e *Endpoint) Serve(ctx context.Context) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	sip, media := make(chan datagram, 16), make(chan datagram, 32)
	var readers sync.WaitGroup
	readers.Go(func() { receive(ctx, e.SIP, sip) })
	readers.Go(func() { receive(ctx, e.Media, media) })
	c := newCall(e)
	defer func() {
		cancel()
		_ = e.SIP.SetReadDeadline(time.Now())
		_ = e.Media.SetReadDeadline(time.Now())
		readers.Wait()
		err = errors.Join(err, c.close())
	}()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	var quit <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			if c.ended {
				return nil
			}
			return ctx.Err()
		case <-quit:
			return nil
		case p := <-sip:
			if p.err != nil {
				return p.err
			}
			if p.from != e.Proxy {
				continue
			}
			r, err := parseRequest(p.data)
			if err != nil {
				continue
			}
			if err := c.request(ctx, r); err != nil {
				return err
			}
			if c.ended && quit == nil {
				quit = time.After(e.Linger)
			}
		case p := <-media:
			if p.err != nil {
				return p.err
			}
			if c.session == nil || c.ended || p.from != c.out.to {
				continue
			}
			if err := c.hear(ctx, p.data); err != nil {
				return err
			}
		case now := <-tick.C:
			if err := c.tick(ctx, now); err != nil {
				return err
			}
		}
	}
}

func newCall(e *Endpoint) *call {
	var b [18]byte
	_, _ = rand.Read(b[:]) // never fails
	return &call{Endpoint: e, tag: hex.EncodeToString(b[:8]), recognized: make(chan string, 1),
		out: stream{conn: e.Media, seq: binary.BigEndian.Uint16(b[8:]), ts: binary.BigEndian.Uint32(b[10:]), ssrc: binary.BigEndian.Uint32(b[14:])}}
}

// close ends the session and waits for the worker calls, which may have a
// kubectl-ate to stop, and for Recognize.
func (c *call) close() error {
	c.recognizing.Wait()
	for _, a := range c.attempts {
		a.Stop()
		a.Wait()
	}
	if c.session == nil {
		return nil
	}
	return c.session.Hangup()
}

// request handles a request from the proxy.
func (c *call) request(ctx context.Context, r request) (err error) {
	switch r.method {
	case "INVITE":
		return c.ring(r)
	case "CANCEL":
		return c.cancel(r)
	}
	if c.answered.IsZero() || r.callID != c.invite.callID || r.fromTag != c.invite.fromTag || r.toTag != c.tag {
		return nil
	}
	switch {
	case r.method == "ACK" && r.seq == c.invite.seq && c.refused:
		c.ended = true
	case r.method == "ACK" && r.seq == c.invite.seq && c.session == nil && !c.ended:
		if c.session, err = voice.Open(c.Session); err != nil {
			return err
		}
		if c.Recognize != nil {
			return nil
		}
		return c.begin(ctx, c.Budget)
	case r.method == "BYE" && r.seq > c.invite.seq:
		if c.session != nil {
			err = c.session.Hangup()
		}
		if n := len(c.attempts); n > 0 {
			c.attempts[n-1].Stop()
		}
		c.ended = true
		return errors.Join(err, sendUDP(c.SIP, sipua.Reply(r.Msg, "200 OK", "", "", "").Bytes(), c.Proxy))
	}
	return nil
}

// ring refuses INVITEs until one comes that it can take. It answers that one
// and its retransmissions, and ignores any other.
func (c *call) ring(r request) error {
	if c.answer != nil {
		if !bytes.Equal(r.Bytes(), c.invite.Bytes()) {
			return nil
		}
		return sendUDP(c.SIP, c.answer, c.Proxy)
	}
	to, err := c.offer(r)
	if err != nil {
		// Without an answer the caller waits until the proxy gives up. The tag
		// is another one than in a later answer, so that no late ACK fits that.
		return sendUDP(c.SIP, sipua.Reply(r.Msg, "488 Not Acceptable Here", c.tag+"-refused", "", "").Bytes(), c.Proxy)
	}
	c.invite, c.out.to = r, to
	if c.Ring == 0 {
		return c.pickUp()
	}
	c.pickUpAt = time.Now().Add(c.Ring)
	c.answer = sipua.Reply(r.Msg, "180 Ringing", c.tag, c.contact(), "").Bytes()
	return sendUDP(c.SIP, c.answer, c.Proxy)
}

func (c *call) contact() string { return fmt.Sprintf("<sip:%s@%s>", c.Extension, port(c.SIP)) }

// cancel answers a CANCEL. One that comes after the answer changes nothing,
// as RFC 3261 section 9.2 has it.
func (c *call) cancel(r request) error {
	status := "200 OK"
	ours := r.callID == c.invite.callID && r.seq == c.invite.seq && sipua.Branch(r.Msg) == sipua.Branch(c.invite.Msg)
	if !ours {
		status = "481 Call/Transaction Does Not Exist"
	}
	if err := sendUDP(c.SIP, sipua.Reply(r.Msg, status, c.tag, "", "").Bytes(), c.Proxy); err != nil {
		return err
	}
	if !ours || !c.answered.IsZero() {
		return nil
	}
	c.refused = true
	return c.respond("487 Request Terminated", "", "")
}

// pickUp answers the call, or refuses one that Answered has already.
func (c *call) pickUp() error {
	if c.Answered != "" {
		err := reserve(c.Answered, c.Session.Tenant, c.invite)
		if errors.Is(err, fs.ErrExist) {
			c.refused = true
			return c.respond("486 Busy Here", "", "")
		}
		if err != nil {
			return err
		}
	}
	local := port(c.Media)
	sdp := strings.Replace(sipua.SDP(local.Addr().String()), "audio 4000 ", fmt.Sprintf("audio %d ", local.Port()), 1)
	return c.respond("200 OK", c.contact(), sdp)
}

// respond sends the final response to the INVITE for the first time.
func (c *call) respond(status, contact, sdp string) error {
	c.answer = sipua.Reply(c.invite.Msg, status, c.tag, contact, sdp).Bytes()
	c.answered, c.wait = time.Now(), 500*time.Millisecond // T1 of RFC 3261
	c.resend = c.answered.Add(c.wait)
	return sendUDP(c.SIP, c.answer, c.Proxy)
}

// begin asks a worker for the reply of the turn.
func (c *call) begin(ctx context.Context, budget time.Duration) error {
	a, err := c.session.Begin(ctx, c.Worker, budget)
	if err != nil {
		return err
	}
	c.attempts = append(c.attempts, a)
	c.waiting, c.paused = true, false
	return nil
}

// recognize has the command looked at while the call goes on.
func (c *call) recognize(ctx context.Context, pcm []int16) {
	c.deadline = time.Now().Add(c.Budget)
	c.recognizing.Go(func() {
		ctx, cancel := context.WithDeadline(ctx, c.deadline)
		defer cancel()
		ok, err := c.Recognize(ctx, pcm)
		switch {
		case err != nil:
			c.recognized <- "failed"
		case ok:
			c.recognized <- "accepted"
		default:
			c.recognized <- "rejected"
		}
	})
}

// decide begins the one turn of a call with Recognize if the command is
// accepted. Else the call goes on without a reply.
func (c *call) decide(ctx context.Context) error {
	select {
	case result := <-c.recognized:
		if err := c.session.Heard(result); err != nil || result != "accepted" {
			return err
		}
		return c.begin(ctx, time.Until(c.deadline))
	default:
		return nil
	}
}

// hear stops the reply when the caller speaks, and begins the next turn when
// the caller is quiet again. With Recognize it waits for the command instead.
func (c *call) hear(ctx context.Context, packet []byte) error {
	if c.Recognize != nil {
		if pcm := c.command.add(packet); pcm != nil {
			c.recognize(ctx, pcm)
		}
		return nil
	}
	begins, ends := c.caller.add(packet)
	if begins && !c.paused {
		if err := c.session.Interrupt(); err != nil {
			return err
		}
		c.attempts[len(c.attempts)-1].Stop()
		c.out.frames = nil
		c.waiting, c.paused = false, true
		return nil
	}
	if ends && c.paused {
		return c.begin(ctx, c.Budget)
	}
	return nil
}

// tick sends what is due at now.
func (c *call) tick(ctx context.Context, now time.Time) error {
	if c.answer == nil || c.ended {
		return nil
	}
	if c.answered.IsZero() {
		if now.Before(c.pickUpAt) {
			return nil
		}
		return c.pickUp()
	}
	if c.session == nil {
		return c.repeatAnswer(now)
	}
	if len(c.attempts) == 0 {
		return c.decide(ctx)
	}
	a := c.attempts[len(c.attempts)-1]
	if len(c.out.frames) > 0 {
		if now.Before(c.out.next) {
			return nil
		}
		return c.session.Frame(a.Grant(), func() error { return c.out.send(ctx, false) })
	}
	if !c.waiting {
		return nil
	}
	done, err := a.Poll(c.session, func(local bool) error {
		c.out.frames = c.Audio
		switch {
		case local:
			c.out.frames = inject.PCMU(440, 8000, 12)
		case c.EvenAudio != nil && a.Grant().Input().Turn%2 == 0:
			c.out.frames = c.EvenAudio
		}
		return c.out.send(ctx, true)
	})
	c.waiting = !done
	return err
}

// repeatAnswer sends the answer again while there is no ACK, as RFC 3261
// sections 13.3.1.4 and 17.2.1 have it.
func (c *call) repeatAnswer(now time.Time) error {
	if now.Sub(c.answered) >= 32*time.Second {
		return errors.New("no ACK to the answer")
	}
	if now.Before(c.resend) {
		return nil
	}
	c.wait = min(2*c.wait, 4*time.Second)
	c.resend = now.Add(c.wait)
	return sendUDP(c.SIP, c.answer, c.Proxy)
}
