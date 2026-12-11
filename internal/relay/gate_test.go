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
	"io"
	"log/slog"
	"net"
	"reflect"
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
		"c1 65537:" + strings.Repeat("x", 65537),                  // too long
	} {
		if cookie, v, err := readNG(bufio.NewReader(strings.NewReader(bad))); err == nil {
			t.Errorf("%.30q read as %q, %#.40v", bad, cookie, v)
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

func ask(t *testing.T, from, gate *net.UDPConn, msg string) string {
	t.Helper()
	if _, err := from.WriteTo([]byte(msg), gate.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if err := from.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := from.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	return string(buf[:n])
}

func TestGateForwards(t *testing.T) {
	g, a, b := udp(t), udp(t), udp(t)
	relaySide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	done := make(chan error, 1)
	go func() { done <- Gate(g, relaySide, slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	req := "a1 d7:command4:pinge"
	if reply := ask(t, a, g, req); reply != "a1 d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne" || <-got != req {
		t.Errorf("reply %q", reply)
	}
	if reply := ask(t, b, g, "b2 d7:command4:pinge"); !strings.HasPrefix(reply, "b2 ") {
		t.Errorf("reply to b %q", reply)
	}
	<-got
	// Over 1024 bytes, two messages in one and a cut message are not sent;
	// the next request still is, and gets its own reply.
	for _, bad := range []string{"c3 d3:sdp1013:" + strings.Repeat("x", 1013) + "e", req + "a2 d7:command4:pinge", "x1 d7:command"} {
		if _, err := a.WriteTo([]byte(bad), g.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if reply := ask(t, b, g, "b3 d7:command4:pinge"); !strings.HasPrefix(reply, "b3 ") || <-got != "b3 d7:command4:pinge" {
			t.Errorf("after %.20q: %q", bad, reply)
		}
	}
	_ = backend.Close()
	if _, err := a.WriteTo([]byte(req), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "NG backend") {
			t.Errorf("Gate ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Gate went on without its backend")
	}
	// The oversize request never reached the backend.
	if len(got) != 0 {
		t.Errorf("backend got %q", <-got)
	}
}
