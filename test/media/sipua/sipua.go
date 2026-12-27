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

// Package sipua is a SIP user agent over UDP for tests whose every message
// is chosen: transactions, dialogs, SDP and the RTP of a play file, and a
// log of each message sent and received.
package sipua

import (
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// Msg is a SIP message: its start line, headers in order with lower-case
// full names, and body.
type Msg struct {
	Start string
	Hdrs  [][2]string
	Body  string
}

// compact maps the compact header names of RFC 3261 section 7.3.3 and
// RFC 4028 to the full ones.
var compact = map[string]string{"v": "via", "f": "from", "t": "to", "i": "call-id", "m": "contact", "l": "content-length",
	"c": "content-type", "e": "content-encoding", "s": "subject", "k": "supported", "x": "session-expires"}

// Parse reads a SIP message.
func Parse(b []byte) (Msg, error) {
	head, body, _ := strings.Cut(string(b), "\r\n\r\n")
	lines := strings.Split(head, "\r\n")
	m := Msg{Start: lines[0], Body: body}
	for _, l := range lines[1:] {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			return m, fmt.Errorf("header without a colon: %q", l)
		}
		k = strings.ToLower(strings.TrimSpace(k))
		if full, ok := compact[k]; ok {
			k = full
		}
		m.Hdrs = append(m.Hdrs, [2]string{k, strings.TrimSpace(v)})
	}
	return m, nil
}

// All returns the values of header name, in order.
func (m Msg) All(name string) []string {
	var out []string
	for _, h := range m.Hdrs {
		if h[0] == name {
			out = append(out, h[1])
		}
	}
	return out
}

// Get returns the first value of header name.
func (m Msg) Get(name string) string {
	if v := m.All(name); len(v) > 0 {
		return v[0]
	}
	return ""
}

// irregular holds the header names that are not each word capitalized.
var irregular = map[string]string{"call-id": "Call-ID", "cseq": "CSeq", "www-authenticate": "WWW-Authenticate", "min-se": "Min-SE"}

// headerName is the name of header h as SIP writes it.
func headerName(h string) string {
	if n, ok := irregular[h]; ok {
		return n
	}
	words := strings.Split(h, "-")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, "-")
}

// Bytes is m on the wire, with a body taken for SDP.
func (m Msg) Bytes() []byte {
	var b strings.Builder
	b.WriteString(m.Start + "\r\n")
	for _, h := range m.Hdrs {
		if h[0] != "content-length" && h[0] != "content-type" {
			fmt.Fprintf(&b, "%s: %s\r\n", headerName(h[0]), h[1])
		}
	}
	if m.Body != "" {
		b.WriteString("Content-Type: application/sdp\r\n")
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n%s", len(m.Body), m.Body)
	return []byte(b.String())
}

// Summary is the start line and the CSeq of m, for the log.
func (m Msg) Summary() string { return m.Start + " (" + m.Get("cseq") + ")" }

// Reply is the response status to req, with toTag added to To if set.
func Reply(req Msg, status, toTag, contact, sdp string) Msg {
	r := Msg{Start: "SIP/2.0 " + status, Body: sdp}
	for _, h := range req.Hdrs {
		switch {
		case h[0] == "via" || h[0] == "from" || h[0] == "call-id" || h[0] == "cseq":
		case h[0] == "record-route" && strings.HasPrefix(status, "2"):
		case h[0] == "to" && toTag != "" && !strings.Contains(h[1], ";tag="):
			h[1] += ";tag=" + toTag
		case h[0] == "to":
		default:
			continue
		}
		r.Hdrs = append(r.Hdrs, h)
	}
	if contact != "" {
		r.Hdrs = append(r.Hdrs, [2]string{"contact", contact})
	}
	return r
}

// SDP is an audio offer or answer at ip, port 4000, that sends nothing.
func SDP(ip string) string {
	return "v=0\r\no=- 1 1 IN IP4 " + ip + "\r\ns=-\r\nc=IN IP4 " + ip + "\r\nt=0 0\r\nm=audio 4000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\n"
}

// Is takes the requests, or final responses, of method.
func Is(method string, response bool) func(Msg) bool {
	return func(m Msg) bool {
		f := strings.Fields(m.Get("cseq"))
		return strings.HasPrefix(m.Start, "SIP/2.0 ") == response && len(f) == 2 && f[1] == method &&
			!strings.HasPrefix(m.Start, "SIP/2.0 1")
	}
}

// Conn is what a UA needs of its UDP socket.
type Conn interface {
	ReadFromUDP(b []byte) (int, *net.UDPAddr, error)
	WriteToUDP(b []byte, to *net.UDPAddr) (int, error)
	SetReadDeadline(t time.Time) error
	LocalAddr() net.Addr
}

// UA sends and receives messages on Conn and logs each to Log.
type UA struct {
	Conn Conn
	Log  io.Writer
}

// Send sends m to to.
func (u UA) Send(m Msg, to *net.UDPAddr) error {
	_, _ = fmt.Fprintf(u.Log, "%s send %s\n", time.Now().UTC().Format(time.RFC3339Nano), m.Summary())
	_, err := u.Conn.WriteToUDP(m.Bytes(), to)
	return err
}

// Recv returns the next message that want takes, within d, and where it
// came from.
func (u UA) Recv(d time.Duration, want func(Msg) bool) (Msg, *net.UDPAddr, error) {
	if err := u.Conn.SetReadDeadline(time.Now().Add(d)); err != nil {
		return Msg{}, nil, err
	}
	buf := make([]byte, 65535)
	for {
		n, from, err := u.Conn.ReadFromUDP(buf)
		if err != nil {
			return Msg{}, nil, err
		}
		m, err := Parse(buf[:n])
		if err != nil {
			return Msg{}, nil, err
		}
		_, _ = fmt.Fprintf(u.Log, "%s recv %s\n", time.Now().UTC().Format(time.RFC3339Nano), m.Summary())
		if want(m) {
			return m, from, nil
		}
	}
}
