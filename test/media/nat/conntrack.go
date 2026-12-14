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

package nat

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Mapping is a UDP flow in the NAT's conntrack table: Inner sent to
// Remote, which sees it from Outer. Timeout is in seconds.
type Mapping struct {
	Inner, Remote, Outer netip.AddrPort
	Timeout              int
	Assured              bool
}

// ParseConntrack returns the IPv4 UDP flows of text, a copy of
// /proc/net/nf_conntrack.
func ParseConntrack(text string) ([]Mapping, error) {
	var out []Mapping
	for l := range strings.Lines(text) {
		f := strings.Fields(l)
		if len(f) < 5 || f[0] != "ipv4" || f[2] != "udp" {
			continue
		}
		m, err := parseUDP(f)
		if err != nil {
			return nil, fmt.Errorf("conntrack line %q: %w", strings.TrimSpace(l), err)
		}
		out = append(out, m)
	}
	return out, nil
}

// parseUDP reads the fields of a UDP line: the timeout, then the original
// and the reply tuple as key=value fields, and the flags in brackets.
func parseUDP(f []string) (Mapping, error) {
	var m Mapping
	var err error
	if m.Timeout, err = strconv.Atoi(f[4]); err != nil {
		return m, err
	}
	tuples := [2]map[string]string{{}, {}}
	for _, kv := range f[5:] {
		if kv == "[ASSURED]" {
			m.Assured = true
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k != "src" && k != "dst" && k != "sport" && k != "dport" {
			continue
		}
		i := 0
		if tuples[0][k] != "" {
			i = 1
		}
		tuples[i][k] = v
	}
	addr := func(t map[string]string, ip, port string) (netip.AddrPort, error) {
		return netip.ParseAddrPort(t[ip] + ":" + t[port])
	}
	var e1, e2, e3 error
	m.Inner, e1 = addr(tuples[0], "src", "sport")
	m.Remote, e2 = addr(tuples[0], "dst", "dport")
	m.Outer, e3 = addr(tuples[1], "dst", "dport")
	return m, errors.Join(e1, e2, e3)
}
