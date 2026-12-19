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
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// A Call is one UA's side of a call: its SIP user, the address it takes
// SIP on, its RTP port, the proxy it sends each request to and its play
// file. A UA answers the first INVITE it gets.
type Call struct {
	User  string
	SIP   netip.AddrPort
	RTP   uint16
	Proxy netip.AddrPort
	Play  playfile.Spec
}

// A runner is the state of a Call that runs.
type runner struct {
	Call
	ua     UA
	self   netip.AddrPort
	sdp    sdpSession
	dlg    *dialog
	server *serverTxn // the last INVITE we answered
	peer   *net.UDPAddr
	media  *media
	done   bool
}

// run runs c on the sockets sip and rtp until its call ends or ctx does.
// It writes sip.log, rtp-out.tsv, rtp-in.tsv and recv.wav into out.
func (c Call) run(ctx context.Context, sip, rtp *net.UDPConn, out string) (err error) {
	var files []*os.File
	defer func() {
		for _, f := range files {
			err = errors.Join(err, f.Close())
		}
	}()
	for _, name := range []string{"sip.log", "rtp-out.tsv", "rtp-in.tsv"} {
		f, err := os.Create(filepath.Join(out, name))
		if err != nil {
			return err
		}
		files = append(files, f)
	}
	r := &runner{Call: c, ua: UA{sip, files[0]}, self: sip.LocalAddr().(*net.UDPAddr).AddrPort()}
	r.sdp = sdpSession{ip: r.self.Addr().String(), id: strconv.FormatInt(time.Now().Unix(), 10)}
	r.media = newMedia(rtp, c.Play, files[1], files[2])
	r.loop(ctx)
	pcm, err := r.media.close()
	if err == nil {
		err = wav.Write(filepath.Join(out, "recv.wav"), 8000, pcm)
	}
	return err
}

type received struct {
	m    Msg
	from *net.UDPAddr
}

// loop takes the UA's messages and timers until r is done or ctx ends.
func (r *runner) loop(ctx context.Context) {
	inner, cancel := context.WithCancel(ctx)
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
			if err != nil {
				continue
			}
			select {
			case msgs <- received{m, from}:
			case <-inner.Done():
			}
		}
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !r.done {
		select {
		case in := <-msgs:
			r.take(in.m, in.from)
		case now := <-tick.C:
			r.tick(now)
		case <-ctx.Done():
			return
		}
	}
}

func (r *runner) contact() string { return "<sip:" + r.User + "@" + r.self.String() + ">" }

// take handles a message that came from from.
func (r *runner) take(m Msg, from *net.UDPAddr) {
	method, _, _ := strings.Cut(m.Start, " ")
	switch method {
	case "INVITE":
		r.invite(m, from)
	case "ACK":
		if r.server != nil {
			r.server.take(m)
		}
	case "BYE":
		if r.dlg == nil || m.Get("call-id") != r.dlg.callID {
			return
		}
		_ = r.ua.Send(Reply(m, "200 OK", "", "", ""), from)
		r.done = true
	}
}

// invite answers an INVITE: the first with 180 and 200, a re-INVITE of
// our call with 200, each with the answer to its offer in the direction
// that pairs with the offer's, and a copy with what we sent last.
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
	r.server, r.peer = &serverTxn{req: m, t1: t1}, from
	if tag != "" {
		ringing := Reply(m, "180 Ringing", tag, r.contact(), "")
		r.server.respond(ringing, now)
		_ = r.ua.Send(ringing, from)
	}
	offer, err := sipmsg.ParseSDP([]byte(m.Body))
	dir := "sendrecv"
	if err == nil && offer.Audio != nil {
		dir = answerDir(offer.Audio.Dir)
	}
	sdp, _ := r.sdp.next(sdpMedia{"audio", r.media.port(), []int{0}, dir}) // PCMU has an rtpmap
	// A hold stops the media before its 200.
	r.answered(m.Body)
	ok := Reply(m, "200 OK", tag, r.contact(), sdp)
	r.server.respond(ok, now)
	_ = r.ua.Send(ok, from)
}

// answered sets the media by the peer's SDP sdp, which pairs with our
// last: the UA sends while the peer receives.
func (r *runner) answered(sdp string) {
	p, err := sipmsg.ParseSDP([]byte(sdp))
	if err != nil || p.Audio == nil || p.Audio.Dir == "sendonly" || p.Audio.Dir == "inactive" {
		r.media.set(false, nil)
		return
	}
	r.media.set(true, net.UDPAddrFromAddrPort(netip.AddrPortFrom(p.ConnAddr, p.Audio.Port)))
}

// tick sends the last INVITE's final response again when its timer says so.
func (r *runner) tick(now time.Time) {
	if r.server != nil {
		if resend, _ := r.server.tick(now); resend {
			_ = r.ua.Send(r.server.last, r.peer)
		}
	}
}
