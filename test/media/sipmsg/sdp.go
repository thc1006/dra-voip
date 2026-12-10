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

package sipmsg

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// SDP is the part of a session description the media tests need.
type SDP struct {
	// ConnAddr is the connection address that applies to the audio stream:
	// the media-level c= if there is one, else the session-level one.
	ConnAddr netip.Addr
	// Audio is nil when there is no audio m-line.
	Audio *Media
	// Version is the o= line's session version, which goes up by one when
	// a UA changes its SDP (RFC 3264 section 8); zero without an o= line.
	Version uint64
}

// Media is the audio m-line.
type Media struct {
	Port         uint16
	Proto        string
	PayloadTypes []uint8
	// RTCPPort and RTCPAddr come from a=rtcp; they stay zero when absent,
	// since the RTP port plus one is only a default for stacks that omit it.
	RTCPPort uint16
	RTCPAddr netip.Addr
	// Dir is the stream's direction: sendrecv, sendonly, recvonly or
	// inactive. A session-level one applies when the stream has none, and
	// sendrecv when neither has one (RFC 3264 section 5.1).
	Dir string
}

var directions = []string{"sendrecv", "sendonly", "recvonly", "inactive"}

// ParseSDP reads a session description. It accepts at most one audio
// m-line, and IPv4 addresses only.
func ParseSDP(b []byte) (SDP, error) {
	var (
		s           SDP
		sessionConn netip.Addr
		mediaConn   netip.Addr
		sessionDir  = "sendrecv"
		inAudio     bool
		sawMedia    bool
	)
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if len(line) < 2 || line[1] != '=' {
			continue
		}
		val := line[2:]
		switch line[0] {
		case 'c':
			a, err := parseConn(val)
			if err != nil {
				return SDP{}, err
			}
			switch {
			case !sawMedia:
				sessionConn = a
			case inAudio:
				mediaConn = a
			}
		case 'm':
			sawMedia = true
			f := strings.Fields(val)
			if len(f) < 4 {
				return SDP{}, fmt.Errorf("sdp: bad m-line %q", line)
			}
			inAudio = f[0] == "audio"
			if !inAudio {
				continue
			}
			if s.Audio != nil {
				return SDP{}, errors.New("sdp: more than one audio m-line")
			}
			m, err := parseMedia(f)
			if err != nil {
				return SDP{}, err
			}
			s.Audio = m
		case 'o':
			f := strings.Fields(val)
			if len(f) != 6 {
				return SDP{}, fmt.Errorf("sdp: bad o= line %q", line)
			}
			v, err := strconv.ParseUint(f[2], 10, 64)
			if err != nil {
				return SDP{}, fmt.Errorf("sdp: bad session version %q", f[2])
			}
			s.Version = v
		case 'a':
			dir := slices.Contains(directions, val)
			switch {
			case dir && !sawMedia:
				sessionDir = val
			case dir && inAudio:
				s.Audio.Dir = val
			case inAudio && strings.HasPrefix(val, "rtcp:"):
				if err := parseRTCP(s.Audio, strings.TrimPrefix(val, "rtcp:")); err != nil {
					return SDP{}, err
				}
			}
		}
	}
	if s.Audio != nil && s.Audio.Dir == "" {
		s.Audio.Dir = sessionDir
	}
	s.ConnAddr = sessionConn
	if mediaConn.IsValid() {
		s.ConnAddr = mediaConn
	}
	if s.Audio != nil && !s.ConnAddr.IsValid() {
		return SDP{}, errors.New("sdp: audio stream without a c= line")
	}
	return s, nil
}

func parseConn(v string) (netip.Addr, error) {
	f := strings.Fields(v)
	if len(f) != 3 || f[0] != "IN" {
		return netip.Addr{}, fmt.Errorf("sdp: bad c= line %q", v)
	}
	if f[1] != "IP4" {
		return netip.Addr{}, fmt.Errorf("sdp: unsupported address type %q, IPv4 only", f[1])
	}
	// A multicast address may carry /ttl.
	host, _, _ := strings.Cut(f[2], "/")
	a, err := netip.ParseAddr(host)
	if err != nil || !a.Is4() {
		return netip.Addr{}, fmt.Errorf("sdp: bad IPv4 address %q", f[2])
	}
	return a, nil
}

func parseMedia(f []string) (*Media, error) {
	port, _, _ := strings.Cut(f[1], "/")
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("sdp: bad audio port %q", f[1])
	}
	m := &Media{Port: uint16(p), Proto: f[2]}
	for _, pt := range f[3:] {
		n, err := strconv.ParseUint(pt, 10, 7)
		if err != nil {
			return nil, fmt.Errorf("sdp: bad payload type %q", pt)
		}
		m.PayloadTypes = append(m.PayloadTypes, uint8(n))
	}
	return m, nil
}

// parseRTCP handles "<port> [IN IP4 <addr>]" (RFC 3605).
func parseRTCP(m *Media, v string) error {
	f := strings.Fields(v)
	if len(f) != 1 && len(f) != 4 {
		return fmt.Errorf("sdp: bad a=rtcp %q", v)
	}
	p, err := strconv.ParseUint(f[0], 10, 16)
	if err != nil {
		return fmt.Errorf("sdp: bad a=rtcp port %q", f[0])
	}
	m.RTCPPort = uint16(p)
	if len(f) == 4 {
		a, err := parseConn(strings.Join(f[1:], " "))
		if err != nil {
			return err
		}
		m.RTCPAddr = a
	}
	return nil
}
