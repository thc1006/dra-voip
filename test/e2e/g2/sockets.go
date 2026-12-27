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

package g2

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Socket is a line of ss -H -a -n -p -O: the socket's netid, state,
// local and peer address, and the processes that hold it, without
// their start ticks. A unix socket's address is its path, or "*".
type Socket struct {
	Netid, State, Local, Peer string
	Holders                   []Process
}

// holder matches a process in ss's users:((...)) column.
var holder = regexp.MustCompile(`\("([^"]*)",pid=(\d+),fd=\d+\)`)

// parseSockets parses what ss -H -a -n -p -O printed, up to a line that it
// cannot read, which is an error.
func parseSockets(text string) ([]Socket, error) {
	var out []Socket
	for l := range strings.Lines(text) {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		// A unix socket's address and peer each add the inode.
		n := 6
		if strings.HasPrefix(f[0], "u_") {
			n = 8
		}
		if len(f) < n {
			return out, fmt.Errorf("ss line %q has %d fields, want at least %d", strings.TrimSpace(l), len(f), n)
		}
		s := Socket{Netid: f[0], State: f[1], Local: f[4], Peer: f[5]}
		if n == 8 {
			s.Peer = f[6]
		}
		for _, m := range holder.FindAllStringSubmatch(strings.Join(f[n:], " "), -1) {
			pid, err := strconv.Atoi(m[2])
			if err != nil {
				return out, fmt.Errorf("ss line %q: %w", strings.TrimSpace(l), err)
			}
			s.Holders = append(s.Holders, Process{PID: pid, Comm: m[1]})
		}
		out = append(out, s)
	}
	return out, nil
}

// hostPort splits addr, the socket's local or peer address; the port is
// -1 for a unix socket or a port ss printed as "*".
func (s Socket) hostPort(addr string) (string, int) {
	i := strings.LastIndexByte(addr, ':')
	if strings.HasPrefix(s.Netid, "u_") || i < 0 {
		return addr, -1
	}
	p, err := strconv.Atoi(addr[i+1:])
	if err != nil {
		p = -1
	}
	return addr[:i], p
}

// listens reports whether the socket takes what others send it: a
// stream socket that listens, an unconnected datagram socket, or a
// named unix datagram socket.
func (s Socket) listens() bool {
	switch {
	case s.State == "LISTEN":
		return true
	case s.Netid == "u_dgr":
		return s.Local != "*"
	case strings.HasPrefix(s.Netid, "u_") || s.Netid == "tcp" || s.Netid == "mptcp":
		return false
	}
	return s.State == "UNCONN" && strings.HasSuffix(s.Peer, ":*")
}
