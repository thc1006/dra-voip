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

// Package sipmsg parses the SIP and SDP messages found in G0 captures.
package sipmsg

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrKeepAlive marks a datagram that is exactly CRLFCRLF (the RFC 5626 ping)
// or exactly CRLF (the pong, which pjproject sends as its UDP keep-alive), so
// a capture walker can count them apart from malformed messages.
var ErrKeepAlive = errors.New("sip: keep-alive")

// Message is the subset of a SIP message the media tests look at.
type Message struct {
	IsRequest   bool
	Method      string
	Status      int
	RequestURI  string
	CallID      string
	FromUser    string
	FromTag     string
	ToTag       string
	CSeqNum     uint32
	CSeqMethod  string
	Via         string // the topmost
	ContentType string
	Body        []byte
}

// compact maps RFC 3261 compact header names (section 7.3.3) to the long
// ones. It leaves out e, k and s.
var compact = map[string]string{
	"i": "call-id", "f": "from", "t": "to", "c": "content-type",
	"l": "content-length", "v": "via", "m": "contact",
}

// single names the headers Parse reads. None has a comma-separated list for
// its value, so none may repeat (RFC 3261 section 7.3.1).
var single = map[string]string{
	"call-id": "Call-ID", "cseq": "CSeq", "from": "From", "to": "To",
	"content-length": "Content-Length", "content-type": "Content-Type",
}

// Parse reads one message from one UDP payload. Bytes after the body that
// Content-Length declares are dropped (RFC 3261 section 18.3). A
// Content-Length past the end of the datagram is an error, and so is a
// header Parse reads, such as Call-ID, appearing twice. A caller walking a
// capture should count a parse error and carry on, not abort.
func Parse(b []byte) (Message, error) {
	if string(b) == "\r\n\r\n" || string(b) == "\r\n" {
		return Message{}, ErrKeepAlive
	}
	head, body, ok := bytes.Cut(b, []byte("\r\n\r\n"))
	if !ok {
		return Message{}, errors.New("sip: no blank line after headers")
	}
	lines := strings.Split(string(head), "\r\n")
	var m Message
	if err := parseStartLine(&m, lines[0]); err != nil {
		return Message{}, err
	}
	hdr := map[string]string{}
	// last is the header being read; keep is false once its value is discarded.
	var last string
	keep := false
	for _, l := range lines[1:] {
		if l != "" && (l[0] == ' ' || l[0] == '\t') {
			if last == "" {
				return Message{}, errors.New("sip: folded line before any header")
			}
			if keep {
				hdr[last] += " " + strings.TrimSpace(l)
			}
			continue
		}
		name, val, ok := strings.Cut(l, ":")
		if !ok {
			return Message{}, fmt.Errorf("sip: malformed header line %q", l)
		}
		name = strings.ToLower(strings.TrimSpace(name))
		if long, ok := compact[name]; ok {
			name = long
		}
		last = name
		// Of a list header such as Via, only the first is kept.
		if _, dup := hdr[name]; dup {
			if s, ok := single[name]; ok {
				return Message{}, fmt.Errorf("sip: repeated %s header", s)
			}
			keep = false
			continue
		}
		keep = true
		hdr[name] = strings.TrimSpace(val)
	}

	if m.CallID = hdr["call-id"]; m.CallID == "" {
		return Message{}, errors.New("sip: no Call-ID")
	}
	// RFC 3261 section 25.1: 1*DIGIT LWS Method, with LWS unfolded above.
	cseq := strings.FieldsFunc(hdr["cseq"], func(r rune) bool { return r == ' ' || r == '\t' })
	if len(cseq) != 2 || !isToken(cseq[1]) {
		return Message{}, fmt.Errorf("sip: bad CSeq %q", hdr["cseq"])
	}
	n, err := strconv.ParseUint(cseq[0], 10, 31) // below 2**31, RFC 3261 section 8.1.1.5
	if err != nil {
		return Message{}, fmt.Errorf("sip: bad CSeq %q", hdr["cseq"])
	}
	m.CSeqNum, m.CSeqMethod = uint32(n), cseq[1]
	via, _, _ := strings.Cut(hdr["via"], ",")
	m.Via = strings.TrimSpace(via)
	m.ContentType = hdr["content-type"]
	if m.FromUser, m.FromTag, err = addrUserTag(hdr["from"]); err != nil {
		return Message{}, fmt.Errorf("sip: From: %w", err)
	}
	if _, m.ToTag, err = addrUserTag(hdr["to"]); err != nil {
		return Message{}, fmt.Errorf("sip: To: %w", err)
	}
	if cl, ok := hdr["content-length"]; ok {
		n, err := strconv.ParseUint(cl, 10, 31)
		if err != nil {
			return Message{}, fmt.Errorf("sip: bad Content-Length %q", cl)
		}
		// RFC 3261 section 18.3: over UDP, bytes past the body are discarded.
		if int(n) > len(body) {
			return Message{}, fmt.Errorf("sip: Content-Length %d but body is %d bytes", n, len(body))
		}
		body = body[:n]
	}
	m.Body = bytes.Clone(body)
	return m, nil
}

// isToken reports whether s is an RFC 3261 section 25.1 token.
func isToken(s string) bool {
	for _, r := range s {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', strings.ContainsRune("-.!%*_+`'~", r):
		default:
			return false
		}
	}
	return s != ""
}

func parseStartLine(m *Message, l string) error {
	if rest, ok := strings.CutPrefix(l, "SIP/2.0 "); ok {
		code, _, _ := strings.Cut(rest, " ")
		n, err := strconv.Atoi(code)
		if err != nil || len(code) != 3 || code[0] < '1' || code[0] > '6' || code[1] < '0' || code[1] > '9' || code[2] < '0' || code[2] > '9' {
			return fmt.Errorf("sip: bad status line %q", l)
		}
		m.Status = n
		return nil
	}
	f := strings.Fields(l)
	if len(f) != 3 || f[2] != "SIP/2.0" {
		return fmt.Errorf("sip: bad start line %q", l)
	}
	m.IsRequest, m.Method, m.RequestURI = true, f[0], f[1]
	return nil
}

// addrUserTag takes a From or To value and returns the URI user and the
// header's tag parameter. A repeated tag is an error (RFC 3261 section 7.3.1).
func addrUserTag(v string) (user, tag string, err error) {
	var uri, params string
	s := v
	if strings.HasPrefix(s, `"`) {
		// Skip a quoted display name, which may hold '<' or ';'.
		i := 1
		for i < len(s) && s[i] != '"' {
			if s[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(s) {
			return "", "", nil
		}
		s = s[i+1:]
	}
	if lt := strings.IndexByte(s, '<'); lt >= 0 {
		rest := s[lt+1:]
		u, after, ok := strings.Cut(rest, ">")
		if !ok {
			return "", "", nil
		}
		uri, params = u, after
	} else {
		// Without brackets, ';' ends the URI and starts header parameters.
		uri, params, _ = strings.Cut(strings.TrimSpace(s), ";")
		params = ";" + params
	}
	seen := false
	for _, p := range splitParams(params) {
		// EQUAL is SWS "=" SWS (RFC 3261 section 25.1).
		if k, val, ok := strings.Cut(p, "="); ok && strings.EqualFold(strings.TrimSpace(k), "tag") {
			if seen {
				return "", "", errors.New("repeated tag parameter")
			}
			tag, seen = strings.TrimSpace(val), true
		}
	}
	_, rest, ok := strings.Cut(uri, ":")
	if !ok {
		return "", tag, nil
	}
	userinfo, _, ok := strings.Cut(rest, "@")
	if !ok {
		return "", tag, nil
	}
	user, _, _ = strings.Cut(userinfo, ":")
	return user, tag, nil
}

// splitParams cuts s at each ';' outside a quoted-string, in which a
// quoted-pair may escape a '"' (RFC 3261 section 25.1).
func splitParams(s string) []string {
	var out []string
	start, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch {
		case quoted && s[i] == '\\':
			i++
		case s[i] == '"':
			quoted = !quoted
		case !quoted && s[i] == ';':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
