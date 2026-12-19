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
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A fakeProxy is a stateless record-routing proxy on loopback for the
// scripts' tests. It forwards a request to the UA named by its
// Request-URI's user, under a Via of its own and, for an INVITE, a
// Record-Route, and a response to the Via below its own. When refuse
// gives a status for a request, it answers that instead and drops the ACK.
// It keeps each message it gets.
type fakeProxy struct {
	conn    *net.UDPConn
	uas     map[string]*net.UDPAddr
	refuse  func(Msg) string
	refused map[string]bool // the branches it answered
	mu      sync.Mutex
	got     []Msg
}

func newFakeProxy(t *testing.T, uas map[string]*net.UDPAddr, refuse func(Msg) string) *fakeProxy {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	p := &fakeProxy{conn: c, uas: uas, refuse: refuse, refused: map[string]bool{}}
	go p.serve()
	return p
}

func (p *fakeProxy) addr() *net.UDPAddr { return p.conn.LocalAddr().(*net.UDPAddr) }

// seen returns the messages p got, in order.
func (p *fakeProxy) seen() []Msg {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.got)
}

func (p *fakeProxy) serve() {
	buf := make([]byte, 65535)
	self := "sip:" + p.addr().String() + ";lr"
	for {
		n, from, err := p.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		m, err := Parse(buf[:n])
		if err != nil {
			continue
		}
		p.mu.Lock()
		p.got = append(p.got, m)
		p.mu.Unlock()
		if strings.HasPrefix(m.Start, "SIP/2.0 ") {
			vias := m.All("via")
			if len(vias) < 2 {
				continue
			}
			m.Hdrs = removeFirst(m.Hdrs, "via")
			_, _ = p.conn.WriteToUDP(m.Bytes(), sentBy(vias[1]))
			continue
		}
		if strings.HasPrefix(m.Start, "ACK ") && p.refused[branch(m)] {
			continue
		}
		if status := p.refuse(m); status != "" {
			p.refused[branch(m)] = true
			_, _ = p.conn.WriteToUDP(Reply(m, status, "fp", "", "").Bytes(), from)
			continue
		}
		if uri(m.Get("route")) == self {
			m.Hdrs = removeFirst(m.Hdrs, "route")
		}
		via := [2]string{"via", "SIP/2.0/UDP " + p.addr().String() + ";branch=z9hG4bKfp" + strings.TrimPrefix(branch(m), "z9hG4bK")}
		m.Hdrs = append([][2]string{via}, m.Hdrs...)
		if strings.HasPrefix(m.Start, "INVITE ") && m.Get("to") != "" && !strings.Contains(m.Get("to"), ";tag=") {
			m.Hdrs = append(m.Hdrs, [2]string{"record-route", "<" + self + ">"})
		}
		user, _, _ := strings.Cut(strings.TrimPrefix(strings.Fields(m.Start)[1], "sip:"), "@")
		if to, ok := p.uas[user]; ok {
			_, _ = p.conn.WriteToUDP(m.Bytes(), to)
		}
	}
}

// removeFirst removes the first header named name.
func removeFirst(hdrs [][2]string, name string) [][2]string {
	for i, h := range hdrs {
		if h[0] == name {
			return append(hdrs[:i:i], hdrs[i+1:]...)
		}
	}
	return hdrs
}

// sentBy is the address of a Via value, its host and port.
func sentBy(via string) *net.UDPAddr {
	f := strings.Fields(via)
	if len(f) < 2 {
		return nil
	}
	host, _, _ := strings.Cut(f[1], ";")
	a, _ := net.ResolveUDPAddr("udp4", host)
	return a
}
