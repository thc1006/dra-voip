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

package relay

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestReadNG(t *testing.T) {
	const pong = "5k2x d6:result4:ponge"
	nested := "c1 d3:sdp12:v=0\r\ne=x:y\r\n4:tagsl1:ai-12ed1:ki0eeee"
	for _, ok := range []string{pong, nested} {
		// A TCP stream may deliver a message a byte at a time.
		r := bufio.NewReader(iotest.OneByteReader(strings.NewReader(ok + pong)))
		for _, want := range []string{ok, pong} {
			if cookie, v, err := readNG(r); err != nil || string(encodeNG(cookie, v)) != want {
				t.Errorf("read %q, %#v, %v; want %q", cookie, v, err, want)
			}
		}
	}
	want := dict{{"sdp", "v=0\r\ne=x:y\r\n"}, {"tags", []any{"a", int64(-12), dict{{"k", int64(0)}}}}}
	if _, v, err := readNG(bufio.NewReader(strings.NewReader(nested))); err != nil || !reflect.DeepEqual(v, want) {
		t.Errorf("read %#v, %v; want %#v", v, err, want)
	}
	for _, bad := range []string{
		"d6:result4:ponge",                  // no cookie
		" d6:result4:ponge",                 // empty cookie
		"c1 x",                              // not bencode
		"c1 d6:result4:pong",                // cut short
		"c1 1-:" + strings.Repeat("x", 263), // bad length
		"c1 03:abc",                         // length with a leading zero
		"c1 i1xe",                           // bad integer
		"c1 ie",                             // no digits
		"c1 i-0e",                           // minus zero
		"c1 i007e",                          // leading zeros
		"c1 i+7e",                           // plus sign
		"c1 di1ei2ee",                       // key not a string
		"c1 d1:ae",                          // key without a value
		"c1 " + strings.Repeat("l", 40) + strings.Repeat("e", 40), // too deep
	} {
		if cookie, v, err := readNG(bufio.NewReader(strings.NewReader(bad))); err == nil {
			t.Errorf("%.30q read as %q, %#v", bad, cookie, v)
		}
	}
}

// A message over maxReply is read to its end and refused (#2220).
func TestReadNGOverLimit(t *testing.T) {
	const pong = "5k2x d6:result4:ponge"
	x := strings.Repeat("x", 65436)
	for _, big := range []string{
		"c1 d3:sdp65436:" + x + "4:sdp265436:" + x + "e",
		"c1 65537:" + x + strings.Repeat("y", 101),
		"c1 l" + strings.Repeat("i0e", 22000) + "e",
	} {
		r := bufio.NewReader(strings.NewReader(big + pong))
		if cookie, _, err := readNG(r); cookie != "c1" || !errors.Is(err, errTooLarge) {
			t.Errorf("%.30q: read cookie %q, %v; want c1, %v", big, cookie, err, errTooLarge)
		}
		if cookie, v, err := readNG(r); err != nil || string(encodeNG(cookie, v)) != pong {
			t.Errorf("%.30q: then read %q, %#v, %v; want %q", big, cookie, v, err, pong)
		}
	}
}

// A message that ends early is the end of the stream, at whatever byte, and
// a length it gives is not trusted.
func TestReadNGCutShort(t *testing.T) {
	const msg = "c1 d3:sdp12:v=0\r\ne=x:y\r\n4:tagsl1:ai-12ed1:ki0eeee"
	var cut []string
	for i := len("c1 "); i < len(msg); i++ {
		cut = append(cut, msg[:i])
	}
	for _, m := range append(cut, "c1 12", "c1 i12", "c1 2:a", "c1 65537:x", "c1 999999999999999999:x") {
		_, v, err := readNG(bufio.NewReader(strings.NewReader(m)))
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%q read as %#v, %v; want the end of the stream", m, v, err)
		}
	}
}

// FuzzReadNG checks that what readNG accepts encodes to the bytes it read.
func FuzzReadNG(f *testing.F) {
	f.Fuzz(func(t *testing.T, b []byte) {
		br := bytes.NewReader(b)
		r := bufio.NewReader(br)
		cookie, v, err := readNG(r)
		if err != nil {
			return
		}
		read := b[:len(b)-br.Len()-r.Buffered()]
		if got := encodeNG(cookie, v); !bytes.Equal(got, read) {
			t.Errorf("read %q, encoded %q", read, got)
		}
	})
}

// pipeBackend is RTPengine's end of the TCP NG connection: it reads each
// request whole and answers with reply in three pieces.
func pipeBackend(t *testing.T, backend net.Conn, got chan<- string) {
	t.Helper()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, err := backend.Read(buf)
			if err != nil {
				return
			}
			req := string(buf[:n])
			got <- req
			cookie, _, _ := strings.Cut(req, " ")
			reply := cookie + " d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
			for _, part := range []string{reply[:3], reply[3:9], reply[9:]} {
				if _, err := backend.Write([]byte(part)); err != nil {
					return
				}
			}
		}
	}()
}

func udp(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// receive returns the next value on c, or fails the test after 5 s.
func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	var v T
	select {
	case v = <-c:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing received within 5s")
	}
	return v
}

func ask(t *testing.T, from, gate *net.UDPConn, msg string) string {
	t.Helper()
	if _, err := from.WriteTo([]byte(msg), gate.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	// The wait only ends a test that hangs, so a loaded host has room.
	if err := from.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := from.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	return string(buf[:n])
}

// The gate answers a reply it cannot send with an error and goes on (#2220).
func TestGateReplyLimits(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	x := strings.Repeat("x", 40000)
	bodies := []string{
		"d6:result2:ok3:sdp40000:" + x + "4:sdp240000:" + x + "e",
		"d3:sdp70000:" + strings.Repeat("x", 70000) + "e",
		// With "k1 ", 65,508 bytes: within maxReply, one over maxDatagram.
		"d3:sdp65492:" + strings.Repeat("x", 65492) + "e",
		"d6:result4:ponge",
	}
	go func() {
		r := bufio.NewReader(backend)
		for _, body := range bodies {
			cookie, _, err := readNG(r)
			if err != nil {
				return
			}
			if _, err := io.WriteString(backend, cookie+" "+body); err != nil {
				return
			}
		}
	}()
	go func() { _ = Gate(g, gateSide, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	over := func(n int) string {
		return string(encodeNG("k1", errorReply(fmt.Errorf("NG reply over %d bytes, outcome unknown", n))))
	}
	for i, want := range []string{over(maxReply), over(maxReply), over(maxDatagram), "k1 d6:result4:ponge"} {
		if reply := ask(t, k, g, "k1 d7:command4:pinge"); reply != want {
			t.Errorf("reply %d: %q, want %q", i, reply, want)
		}
	}
}

// With maxQueued requests waiting, the gate refuses the next one at once.
func TestGateQueueFull(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	// RTPengine takes the first request and answers nothing.
	got := make(chan string, 1)
	go func() {
		cookie, _, _ := readNG(bufio.NewReader(backend))
		got <- cookie
	}()
	go func() { _ = Gate(g, gateSide, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	for i := range maxQueued + 1 {
		if _, err := k.WriteTo(encodeNG("q"+strconv.Itoa(i), dict{{"command", "ping"}}), g.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			receive(t, got)
		}
	}
	if reply, want := ask(t, k, g, "k2 d7:command4:pinge"), refusal("k2", "NG queue full"); reply != want {
		t.Errorf("reply %q, want %q", reply, want)
	}
}

// A request is answered once: after the reply that the gate sent when its
// deadline was stopped, a refusal from serveNG goes nowhere.
func TestNGRequestAnsweredOnce(t *testing.T) {
	var sent []any
	req := &ngRequest{send: func(v any) { sent = append(sent, v) }}
	req.timer = time.AfterFunc(time.Minute, func() {})
	if !req.stop() {
		t.Fatal("deadline passed before it was stopped")
	}
	req.send("reply")
	req.reply("refusal")
	if !slices.Equal(sent, []any{"reply"}) {
		t.Errorf("sent %v, want the reply only", sent)
	}
}

// A rollback is over at its deadline though Kamailio hears nothing, so the
// gate takes a copy that comes later.
func TestRollbackOverAtDeadline(t *testing.T) {
	req := newRequest("k1", testRollback, func(v any) { t.Errorf("sent %v", v) }, time.Minute)
	req.expire(time.Minute)
	if !req.over.Load() {
		t.Error("the rollback is not over")
	}
}

// A request over 1024 bytes is not sent, so it has no outcome to record.
func TestEncodeRequestOverLimit(t *testing.T) {
	if msg, err := encodeRequest("e1", dict{{"sdp", strings.Repeat("x", 1013)}}); msg != nil || !errors.Is(err, errOverRequest) {
		t.Errorf("encoded %.20q, %v; want nil, %v", msg, err, errOverRequest)
	}
}

func TestGateForwards(t *testing.T) {
	g, a, b := udp(t), udp(t), udp(t)
	relaySide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	done := make(chan error, 1)
	go func() { done <- Gate(g, relaySide, slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	req := "a1 d7:command4:pinge"
	if reply := ask(t, a, g, req); reply != "a1 d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne" || receive(t, got) != req {
		t.Errorf("reply %q", reply)
	}
	if reply := ask(t, b, g, "b2 d7:command4:pinge"); !strings.HasPrefix(reply, "b2 ") {
		t.Errorf("reply to b %q", reply)
	}
	receive(t, got)
	// A request over either limit, two messages in one and a cut message are
	// not sent but answered with an error; the next request still is sent.
	for _, c := range []struct{ req, want string }{
		{"c3 d3:sdp1013:" + strings.Repeat("x", 1013) + "e", refusal("c3", "NG request over 1024 bytes for RTPengine")},
		{"c4 " + strings.Repeat("x", 1200), refusal("c4", "NG request over 1117 bytes")},
		{req + "a2 d7:command4:pinge", refusal("a1", "more than one NG message")},
		{"x1 d7:command", refusal("x1", "not an NG message: EOF")},
	} {
		if reply := ask(t, a, g, c.req); reply != c.want {
			t.Errorf("%.20q: reply %q, want %q", c.req, reply, c.want)
		}
		if reply := ask(t, b, g, "b3 d7:command4:pinge"); !strings.HasPrefix(reply, "b3 ") || receive(t, got) != "b3 d7:command4:pinge" {
			t.Errorf("after %.20q: %q", c.req, reply)
		}
	}
	_ = backend.Close()
	if reply, want := ask(t, a, g, req), refusal("a1", "NG backend: io: read/write on closed pipe, outcome unknown"); reply != want {
		t.Errorf("without a backend: reply %q, want %q", reply, want)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "NG backend") {
			t.Errorf("Gate ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Gate went on without its backend")
	}
	// None of the refused requests reached the backend.
	if len(got) != 0 {
		t.Errorf("backend got %q", <-got)
	}
}
