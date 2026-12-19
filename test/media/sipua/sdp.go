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
	"fmt"
	"strings"
)

// rtpmaps names the payload types a script may offer.
var rtpmaps = map[int]string{0: "PCMU/8000", 8: "PCMA/8000", 96: "H264/90000", 101: "telephone-event/8000"}

// An sdpMedia is one m-line: its kind (audio or video), port, payload
// types and direction, which stays out when empty.
type sdpMedia struct {
	kind     string
	port     int
	payloads []int
	dir      string
}

// An sdpSession is one UA's SDP: each offer or answer it sends that
// differs from the last one has the next o= version, and one that does not
// is the last one's bytes (RFC 3264 section 8).
type sdpSession struct {
	ip      string
	id      string
	version int
	media   string // the m-lines and attributes of the last SDP
	last    string
}

// next is the SDP of media at s's address.
func (s *sdpSession) next(media ...sdpMedia) (string, error) {
	var b strings.Builder
	for _, m := range media {
		pts := make([]string, len(m.payloads))
		for i, pt := range m.payloads {
			pts[i] = fmt.Sprint(pt)
		}
		fmt.Fprintf(&b, "m=%s %d RTP/AVP %s\r\n", m.kind, m.port, strings.Join(pts, " "))
		for _, pt := range m.payloads {
			name, ok := rtpmaps[pt]
			if !ok {
				return "", fmt.Errorf("no rtpmap for payload type %d", pt)
			}
			fmt.Fprintf(&b, "a=rtpmap:%d %s\r\n", pt, name)
		}
		if m.dir != "" {
			b.WriteString("a=" + m.dir + "\r\n")
		}
	}
	if b.String() == s.media {
		return s.last, nil
	}
	s.version++
	s.media = b.String()
	s.last = fmt.Sprintf("v=0\r\no=- %s %d IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\n", s.id, s.version, s.ip, s.ip) + s.media
	return s.last, nil
}

// answerDir is the direction of the answer to an offer of direction dir:
// the answerer receives what the offerer sends (RFC 3264 section 6.1).
func answerDir(dir string) string {
	switch dir {
	case "sendonly":
		return "recvonly"
	case "recvonly":
		return "sendonly"
	}
	return dir
}
