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
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

const limit = 20 * time.Second // of any wait for what must come

func socket(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// lab is the proxy and the relay around an Endpoint that serves.
type lab struct {
	t            *testing.T
	e            *Endpoint
	proxy, relay *net.UDPConn
	events       chan voice.Event
	done         chan error
	stop         context.CancelFunc
}

func start(t *testing.T, e *Endpoint) *lab {
	l := &lab{t: t, e: e, proxy: socket(t), relay: socket(t), events: make(chan voice.Event, 1024), done: make(chan error, 1)}
	e.SIP, e.Media = socket(t), socket(t)
	e.Proxy, e.Relays, e.Extension = port(l.proxy), []netip.Addr{port(l.relay).Addr()}, "9910"
	e.Low, e.High = port(l.relay).Port(), port(l.relay).Port()
	e.Session.Tenant = "lab"
	e.Session.Record = func(v voice.Event) error { l.events <- v; return nil }
	ctx, cancel := context.WithCancel(t.Context())
	l.stop = cancel
	t.Cleanup(cancel)
	go func() { l.done <- e.Serve(ctx) }()
	return l
}

func (l *lab) send(from, to *net.UDPConn, b []byte) {
	l.t.Helper()
	if err := sendUDP(from, b, port(to)); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) receive(c *net.UDPConn) []byte {
	l.t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(limit)); err != nil {
		l.t.Fatal(err)
	}
	b := make([]byte, maxDatagram)
	n, err := c.Read(b)
	if err != nil {
		l.t.Fatal(err)
	}
	return b[:n]
}

// silent fails if the relay gets a packet within three packet times.
func (l *lab) silent() {
	l.t.Helper()
	if err := l.relay.SetReadDeadline(time.Now().Add(3 * inject.PTime)); err != nil {
		l.t.Fatal(err)
	}
	if n, err := l.relay.Read(make([]byte, maxDatagram)); !errors.Is(err, os.ErrDeadlineExceeded) {
		l.t.Fatalf("the relay got %d bytes, %v, want nothing", n, err)
	}
}

// event waits for an event of the kind in the turn.
func (l *lab) event(kind string, turn uint64) {
	l.t.Helper()
	timeout := time.After(limit)
	for {
		select {
		case v := <-l.events:
			if v.Kind == kind && v.Action.Turn == turn {
				return
			}
		case err := <-l.done:
			l.t.Fatalf("Serve() = %v before event %s of turn %d", err, kind, turn)
		case <-timeout:
			l.t.Fatalf("no event %s of turn %d", kind, turn)
		}
	}
}

func (l *lab) invite() []byte {
	sdp := strings.Replace(sipua.SDP("127.0.0.1"), "audio 4000 ", fmt.Sprintf("audio %d ", port(l.relay).Port()), 1)
	return message("INVITE", callee, sdp, 1)
}

// answer sends the INVITE and returns the To header of the 200 OK.
func (l *lab) answer() string {
	l.t.Helper()
	l.send(l.proxy, l.e.SIP, l.invite())
	m, err := sipua.Parse(l.receive(l.proxy))
	if err != nil || m.Start != "SIP/2.0 200 OK" || tag(m.Get("to")) == "" ||
		!strings.Contains(m.Body, fmt.Sprintf("m=audio %d ", port(l.e.Media).Port())) {
		l.t.Fatalf("answer %+v, %v, want a 200 OK with a tag and the media port", m, err)
	}
	return m.Get("to")
}

func (l *lab) ack(to string) { l.t.Helper(); l.send(l.proxy, l.e.SIP, message("ACK", to, "", 1)) }

// responds sends the request b from the proxy and returns its response, which
// has to have the status. The endpoint may repeat the answer to the INVITE
// before it.
func (l *lab) responds(b []byte, status string) []byte {
	l.t.Helper()
	req, err := sipua.Parse(b)
	if err != nil {
		l.t.Fatal(err)
	}
	l.send(l.proxy, l.e.SIP, b)
	got := l.receive(l.proxy)
	for !bytes.Contains(got, []byte("\r\nCSeq: "+req.Get("cseq")+"\r\n")) {
		got = l.receive(l.proxy)
	}
	if !bytes.HasPrefix(got, []byte("SIP/2.0 "+status)) {
		l.t.Fatalf("response to %q is %q, want %s", b, got, status)
	}
	return got
}

// speak sends quiet frames of the caller from the relay.
func (l *lab) speak(frames int) {
	l.t.Helper()
	for i, f := range inject.PCMU(0, 0, frames) {
		l.send(l.relay, l.e.Media, inject.Packet(i == 0, uint16(i), uint32(i*inject.Samples), 1, f))
	}
}

func (l *lab) bye(to string) {
	l.t.Helper()
	l.responds(message("BYE", to, "", 2), "200 OK")
}

func (l *lab) served() {
	l.t.Helper()
	select {
	case err := <-l.done:
		if err != nil {
			l.t.Errorf("Serve() = %v", err)
		}
	case <-time.After(limit):
		l.t.Error("Serve did not return after BYE")
	}
}

// reply receives the frames as one RTP stream from its marker on.
func (l *lab) reply(frames [][]byte) {
	l.t.Helper()
	first := l.receive(l.relay)
	if len(first) < 12 {
		l.t.Fatalf("first packet %x", first)
	}
	seq, ts, ssrc := binary.BigEndian.Uint16(first[2:]), binary.BigEndian.Uint32(first[4:]), binary.BigEndian.Uint32(first[8:])
	for i, f := range frames {
		got := first
		if i > 0 {
			got = l.receive(l.relay)
		}
		if want := inject.Packet(i == 0, seq+uint16(i), ts+uint32(i*inject.Samples), ssrc, f); !bytes.Equal(got, want) {
			l.t.Fatalf("packet %d is %x, want %x", i, got, want)
		}
	}
}

// stalled gives no answer before its ctx ends, and then tells ended and
// waits for release.
type stalled struct {
	voice.Trusted
	ended, release chan struct{}
}

func (w stalled) Ask(ctx context.Context, _ voice.Assignment, _ wire.Turn) (string, error) {
	<-ctx.Done()
	close(w.ended)
	<-w.release
	return voice.Phrase, nil
}

func newStalled() stalled {
	return stalled{ended: make(chan struct{}), release: make(chan struct{})}
}

func TestReply(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
	to := l.answer()
	l.ack(to)
	l.ack(to)
	l.reply(l.e.Audio)
	l.silent()
	l.bye(to)
	l.served()
}

func TestShadow(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 5)})
	to := l.answer()
	l.ack(to)
	l.event("shadow-start", 1)
	l.silent()
	l.bye(to)
	l.served()
}

func TestFallback(t *testing.T) {
	w := newStalled()
	close(w.release)
	l := start(t, &Endpoint{Worker: w, Budget: time.Millisecond, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
	to := l.answer()
	l.ack(to)
	l.reply(inject.PCMU(440, 8000, 12))
	l.silent()
	l.bye(to)
	l.served()
}

// TestOtherMessages sends what is not for the call before its ACK.
func TestOtherMessages(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
	l.send(l.relay, l.e.SIP, l.invite()) // not the proxy
	l.send(l.proxy, l.e.SIP, []byte("x"))
	l.send(l.proxy, l.e.SIP, make([]byte, maxDatagram+1))
	l.send(l.relay, l.e.Media, []byte("x"))
	to := l.answer()
	l.send(l.proxy, l.e.SIP, l.invite())
	if again := l.receive(l.proxy); !bytes.Contains(again, []byte(to)) {
		t.Errorf("answer to a second INVITE %q, want the first answer", again)
	}
	other := bytes.Replace(l.invite(), []byte("case1"), []byte("case2"), 1)
	l.send(l.proxy, l.e.SIP, other)
	l.ack(callee + ";tag=other")
	l.send(l.proxy, l.e.SIP, message("ACK", to, "", 7))
	l.send(l.relay, l.e.SIP, message("ACK", to, "", 1))
	l.send(l.proxy, l.e.SIP, message("BYE", to+"x", "", 2))
	l.send(l.proxy, l.e.SIP, message("BYE", to, "", 1))
	l.silent()
	l.ack(to)
	l.reply(l.e.Audio)
	l.bye(to)
	l.served()
}

// TestRefuse has an INVITE come twice that the endpoint cannot take, and then
// one that it can, whose answer gets a late ACK of the refusal first.
func TestRefuse(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
	bad := bytes.Replace(l.invite(), []byte("RTP/AVP 0"), []byte("RTP/AVP 8"), 1)
	var refused string
	for range 2 {
		m, err := sipua.Parse(l.responds(bad, "488 "))
		if err != nil || tag(m.Get("to")) == "" || (refused != "" && m.Get("to") != refused) {
			t.Fatalf("refusal %+v, %v, want the same To tag each time", m, err)
		}
		refused = m.Get("to")
		l.ack(refused)
	}
	l.silent()
	to := l.answer()
	l.ack(refused)
	l.silent()
	l.ack(to)
	l.reply(l.e.Audio)
	l.bye(to)
	l.served()
}

// TestHangupWaitsForWorker has BYE come while the worker thinks: Serve ends
// the worker call, and returns only after it.
func TestHangupWaitsForWorker(t *testing.T) {
	w := newStalled()
	l := start(t, &Endpoint{Worker: w, Budget: limit, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
	to := l.answer()
	l.ack(to)
	l.event("assigned", 1)
	l.bye(to)
	<-w.ended
	select {
	case err := <-l.done:
		t.Errorf("Serve() = %v while a worker call runs", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(w.release)
	l.served()
	l.silent()
}

func TestCancel(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Ring: limit, Answered: t.TempDir(), Session: voice.Config{Live: true}})
	cancel := message("CANCEL", callee, "", 1)
	l.responds(cancel, "481")
	// The INVITE also has the caller's Via, the CANCEL only the proxy's.
	invite := bytes.Replace(l.invite(), []byte("From:"), []byte("Via: SIP/2.0/UDP 192.0.2.1;branch=z9hG4bKcaller\r\nFrom:"), 1)
	ringing := l.responds(invite, "180")
	if again := l.responds(invite, "180"); !bytes.Equal(again, ringing) {
		t.Errorf("a second INVITE gets %q, want %q", again, ringing)
	}
	m, err := sipua.Parse(ringing)
	if err != nil {
		t.Fatal(err)
	}
	l.ack(m.Get("to"))
	l.send(l.proxy, l.e.SIP, message("BYE", m.Get("to"), "", 2))
	l.responds(message("CANCEL", callee, "", 2), "481")
	l.responds(bytes.Replace(cancel, []byte("case1"), []byte("case2"), 1), "481")
	l.responds(bytes.Replace(cancel, []byte("bKlab"), []byte("bKother"), 1), "481")

	l.responds(cancel, "200")
	terminated := l.receive(l.proxy)
	if want := "SIP/2.0 487 Request Terminated\r\n"; !bytes.HasPrefix(terminated, []byte(want)) || !bytes.Contains(terminated, []byte("CSeq: 1 INVITE")) {
		t.Fatalf("after the CANCEL %q, want %q to the INVITE", terminated, want)
	}
	if again := l.receive(l.proxy); !bytes.Equal(again, terminated) {
		t.Errorf("without an ACK the endpoint sent %q, want the 487 again", again)
	}
	l.ack(m.Get("to"))
	l.served()
	l.silent()
	if calls, err := os.ReadDir(l.e.Answered); len(calls) != 0 || err != nil {
		t.Errorf("a canceled call counts as answered: %v, %v", calls, err)
	}
}

func TestLateCancel(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Ring: inject.PTime, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
	begin := time.Now()
	l.responds(l.invite(), "180")
	m, err := sipua.Parse(l.receive(l.proxy))
	if err != nil || m.Start != "SIP/2.0 200 OK" || time.Since(begin) < l.e.Ring {
		t.Fatalf("%+v, %v %s after the INVITE, want the 200 OK after %s", m, err, time.Since(begin), l.e.Ring)
	}
	l.responds(message("CANCEL", callee, "", 1), "200")
	l.ack(m.Get("to"))
	l.reply(l.e.Audio)
	l.bye(m.Get("to"))
	l.served()
}

func TestLinger(t *testing.T) {
	t.Run("BYE", func(t *testing.T) {
		w := newStalled()
		close(w.release)
		l := start(t, &Endpoint{Worker: w, Budget: limit, Linger: limit, Session: voice.Config{Live: true}})
		to := l.answer()
		l.ack(to)
		l.event("assigned", 1)
		l.bye(to)
		<-w.ended
		l.bye(to)
		for i, f := range append(inject.PCMU(550, 8000, 3), inject.PCMU(0, 0, 10)...) {
			l.send(l.relay, l.e.Media, inject.Packet(i == 0, uint16(i), uint32(i*inject.Samples), 1, f))
		}
		l.silent()
		l.bye(to)
		l.stop()
		l.served()
	})
	t.Run("BYE again and again", func(t *testing.T) {
		l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Linger: 5 * inject.PTime})
		to := l.answer()
		l.ack(to)
		l.bye(to)
		for end := time.After(limit); ; {
			select {
			case err := <-l.done:
				if err != nil {
					t.Errorf("Serve() = %v", err)
				}
				return
			case <-end:
				t.Fatal("each BYE makes the endpoint stay longer")
			case <-time.After(inject.PTime / 4):
				l.send(l.proxy, l.e.SIP, message("BYE", to, "", 2))
			}
		}
	})
	t.Run("BYE before the ACK", func(t *testing.T) {
		l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Linger: 200 * time.Millisecond, Session: voice.Config{Live: true}})
		to := l.answer()
		l.bye(to)
		l.ack(to)
		l.served()
		if len(l.events) != 0 {
			t.Errorf("an ACK after the BYE opened a session: %+v", <-l.events)
		}
	})
	t.Run("CANCEL", func(t *testing.T) {
		l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Ring: limit, Linger: limit})
		cancel := message("CANCEL", callee, "", 1)
		l.responds(l.invite(), "180")
		ok := l.responds(cancel, "200")
		m, err := sipua.Parse(l.receive(l.proxy))
		if err != nil || m.Start != "SIP/2.0 487 Request Terminated" {
			t.Fatalf("after the CANCEL %+v, %v, want the 487", m, err)
		}
		l.ack(m.Get("to"))
		if again := l.responds(cancel, "200"); !bytes.Equal(again, ok) {
			t.Errorf("a second CANCEL gets %q, want %q", again, ok)
		}
		l.stop()
		l.served()
	})
}

func TestInterrupt(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 500), EvenAudio: inject.PCMU(880, 8000, 2), Session: voice.Config{Live: true}})
	to := l.answer()
	l.ack(to)
	l.reply(l.e.Audio[:1])
	// Whoever speaks first from another address is not the source that counts.
	l.send(l.proxy, l.e.Media, inject.Packet(true, 9, 9*inject.Samples, 2, inject.PCMU(550, 8000, 1)[0]))
	for i, f := range append(inject.PCMU(550, 8000, 3), inject.PCMU(0, 0, 10)...) {
		if i == 3 {
			l.event("interrupt", 1)
			for {
				_ = l.relay.SetReadDeadline(time.Now().Add(time.Millisecond))
				if _, err := l.relay.Read(make([]byte, maxDatagram)); err != nil {
					break
				}
			}
			l.silent()
		}
		l.send(l.relay, l.e.Media, inject.Packet(i == 0, uint16(i), uint32(i*inject.Samples), 1, f))
	}
	l.event("start", 2)
	l.reply(l.e.EvenAudio)
	l.bye(to)
	l.served()
}

// TestOtherMedia plays the caller's tone from an address that is not the relay.
func TestOtherMedia(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 20), Session: voice.Config{Live: true}})
	to := l.answer()
	l.ack(to)
	l.event("start", 1)
	for i, f := range append(inject.PCMU(550, 8000, 5), inject.PCMU(0, 0, 12)...) {
		l.send(l.proxy, l.e.Media, inject.Packet(i == 0, uint16(i), uint32(i*inject.Samples), 1, f))
	}
	l.reply(l.e.Audio)
	l.silent()
	l.bye(to)
	l.served()
}

// TestInterruptStopsWorker has the caller speak while the worker thinks.
func TestInterruptStopsWorker(t *testing.T) {
	w := newStalled()
	close(w.release)
	l := start(t, &Endpoint{Worker: w, Budget: time.Minute, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
	to := l.answer()
	l.ack(to)
	l.event("assigned", 1)
	for i, f := range inject.PCMU(550, 8000, 3) {
		l.send(l.relay, l.e.Media, inject.Packet(i == 0, uint16(i), uint32(i*inject.Samples), 1, f))
	}
	select {
	case <-w.ended:
	case <-time.After(limit):
		t.Error("the worker call goes on after the interrupt")
	}
	l.silent()
	l.bye(to)
	l.served()
}

func TestRecognize(t *testing.T) {
	for _, tc := range []struct {
		event  string
		answer Recognizer
		audio  [][]byte
	}{
		{"speech-accepted", func(_ context.Context, pcm []int16) (bool, error) {
			return len(pcm) == commandFrames*inject.Samples, nil
		}, inject.PCMU(660, 8000, 5)},
		{"speech-rejected", func(context.Context, []int16) (bool, error) { return false, nil }, nil},
		{"speech-failed", func(context.Context, []int16) (bool, error) { return true, errors.New("no model") }, nil},
	} {
		t.Run(tc.event, func(t *testing.T) {
			l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 5), Recognize: tc.answer, Session: voice.Config{Live: true}})
			to := l.answer()
			l.ack(to)
			l.event("open", 1)
			l.speak(commandFrames)
			l.event(tc.event, 1)
			if tc.audio != nil {
				l.reply(tc.audio)
			}
			l.silent()
			l.bye(to)
			l.served()
		})
	}
}

// TestRecognizeStops has a recognizer that answers only once its time is over,
// by the budget or by the end of the call.
func TestRecognizeStops(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget time.Duration
		err    error
		event  string // before the BYE, if any
	}{
		{"failure", inject.PTime, context.DeadlineExceeded, "speech-failed"},
		{"late yes", inject.PTime, nil, "shadow-fallback"},
		{"hangup", time.Hour, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var returned atomic.Bool
			started := make(chan struct{})
			l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: tc.budget, Recognize: func(ctx context.Context, _ []int16) (bool, error) {
				close(started)
				<-ctx.Done()
				time.Sleep(inject.PTime)
				returned.Store(true)
				return true, tc.err
			}})
			to := l.answer()
			l.ack(to)
			l.event("open", 1)
			l.speak(commandFrames)
			<-started
			if tc.event != "" {
				l.event(tc.event, 1)
			}
			l.bye(to)
			l.served()
			if !returned.Load() {
				t.Error("Serve did not wait for the recognizer")
			}
		})
	}
}

func TestRepeatAnswer(t *testing.T) {
	c := newCall(&Endpoint{SIP: socket(t), Media: socket(t), Proxy: port(socket(t))})
	now := time.Now()
	c.answer, c.answered, c.wait = []byte("200"), now, 500*time.Millisecond
	c.resend = now.Add(c.wait)
	var sent []time.Duration
	for at := time.Duration(0); ; at += 100 * time.Millisecond {
		before := c.resend
		if err := c.repeatAnswer(now.Add(at)); err != nil {
			if at != 32*time.Second {
				t.Errorf("gave up after %s, want 32s", at)
			}
			break
		}
		if c.resend != before {
			sent = append(sent, at)
		}
	}
	// 0.5, 1.5, 3.5, 7.5 s and then every 4 s
	if len(sent) != 10 || sent[0] != 500*time.Millisecond || sent[3] != 7500*time.Millisecond || sent[9]-sent[8] != 4*time.Second {
		t.Errorf("200 OK repeated after %v", sent)
	}
}

func TestSendUDPFails(t *testing.T) {
	c := socket(t)
	to := port(c)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sendUDP(c, []byte{1}, to); err == nil {
		t.Error("sendUDP on a closed socket = nil")
	}
}
