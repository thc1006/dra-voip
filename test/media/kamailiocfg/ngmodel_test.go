//go:build g0a && linux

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

package kamailiocfg_test

import (
	"bytes"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ngModel is a fake RTPengine with a session per call-id, as mr26.0.1.33
// keeps them: an offer creates the session or cancels its pending end, an
// answer fails for an unknown call-id and otherwise cancels the end, and a
// delete ends the session after deleteDelay, or answers ok for an unknown
// call-id. Each request runs on a goroutine of its own, and one whose
// cookie was seen gets the first one's reply, as the cookie cache gives:
// a copy that Kamailio resends while the first is held applies nothing.
// It passes every request on to got and fails those that hold failOn.
type ngModel struct {
	ngBackend
	deleteDelay time.Duration
	holdOn      atomic.Pointer[string]
	holdFor     atomic.Int64
	released    atomic.Pointer[chan struct{}]

	mu       sync.Mutex
	sessions map[string]time.Time // call-id to the session's end, zero while none is due
	offers   map[string]time.Time // call-id to when its last offer came
	replies  map[string]*ngReply  // by cookie
}

type ngReply struct {
	ready chan struct{}
	b     []byte
}

func newNGModel(t *testing.T) *ngModel {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	m := &ngModel{sessions: map[string]time.Time{}, offers: map[string]time.Time{}, replies: map[string]*ngReply{}}
	m.addr, m.got = c.LocalAddr().String(), make(chan []byte, 32)
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			cookie, req, _ := bytes.Cut(bytes.Clone(buf[:n]), []byte(" "))
			select {
			case m.got <- req:
			default:
			}
			m.mu.Lock()
			r, seen := m.replies[string(cookie)]
			if !seen {
				r = &ngReply{ready: make(chan struct{})}
				m.replies[string(cookie)] = r
				if ngField(req, "command") == "offer" {
					m.offers[ngField(req, "call-id")] = time.Now()
				}
			}
			m.mu.Unlock()
			go func() {
				if !seen {
					r.b = m.apply(req)
					close(r.ready)
				}
				<-r.ready
				// Not append(cookie, ...): cookie shares its array with req.
				_, _ = c.WriteToUDP(slices.Concat(cookie, []byte(" "), r.b), from)
			}()
		}
	}()
	return m
}

// hold makes the requests that hold pattern wait d before they reach the
// model, or, for d 0, until release is called.
func (m *ngModel) hold(pattern string, d time.Duration) (release func()) {
	c := make(chan struct{})
	m.holdFor.Store(int64(d))
	m.released.Store(&c)
	m.holdOn.Store(&pattern)
	return func() { close(c) }
}

// apply holds req if it is held, applies it, and returns the reply.
func (m *ngModel) apply(req []byte) []byte {
	if h := m.holdOn.Load(); h != nil && bytes.Contains(req, []byte(*h)) {
		if d := time.Duration(m.holdFor.Load()); d > 0 {
			time.Sleep(d) //nolint:forbidigo // the fake relay holds the request
		} else {
			<-*m.released.Load()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if f := m.failOn.Load(); f != nil && bytes.Contains(req, []byte(*f)) {
		return []byte("d12:error-reason4:test6:result5:errore")
	}
	id := ngField(req, "call-id")
	end, ok := m.sessions[id]
	live := ok && (end.IsZero() || time.Now().Before(end))
	switch ngField(req, "command") {
	case "ping":
		// rtpengine.enable pings and keeps the relay disabled without it.
		return []byte("d6:result4:ponge")
	case "answer":
		if !live {
			return []byte("d12:error-reason15:Unknown call-id6:result5:errore")
		}
		m.sessions[id] = time.Time{}
	case "delete":
		if live {
			m.sessions[id] = time.Now().Add(m.deleteDelay)
		}
		return []byte("d6:result2:oke")
	default:
		m.sessions[id] = time.Time{}
	}
	return fmt.Appendf(nil, "d3:sdp%d:%s6:result2:oke", len(relaySDP), relaySDP)
}

// next returns the next request m got with command that holds part, within
// 5 s each.
func (m *ngModel) next(t *testing.T, command, part string) []byte {
	t.Helper()
	for {
		if r := recv(t, m.got, command); ngField(r, "command") == command && bytes.Contains(r, []byte(part)) {
			return r
		}
	}
}

// session reports whether the model has a session of call-id id now.
func (m *ngModel) session(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	end, ok := m.sessions[id]
	return ok && (end.IsZero() || time.Now().Before(end))
}

// lastOffer returns when the last offer of call-id id came, or zero.
func (m *ngModel) lastOffer(id string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.offers[id]
}

// noSession fails unless the session of id is gone within wait.
func (m *ngModel) noSession(t *testing.T, id string, wait time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(wait); m.session(id); {
		if time.Now().After(deadline) {
			t.Fatalf("the relay still has a session of %s after %v", id, wait)
		}
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval
	}
}

// ngField returns the string value of key in the bencoded request req.
func ngField(req []byte, key string) string {
	_, rest, ok := bytes.Cut(req, fmt.Appendf(nil, "%d:%s", len(key), key))
	if !ok {
		return ""
	}
	n, v, _ := bytes.Cut(rest, []byte(":"))
	l, err := strconv.Atoi(string(n))
	if err != nil || l > len(v) {
		return ""
	}
	return string(v[:l])
}

// dialog returns the h_entry and h_id of call's dialog, from dlg.list.
func (k *g2) dialog(call string) (entry, id string) {
	k.t.Helper()
	for l := range strings.Lines(string(k.kamcmd("dlg.list"))) {
		name, v, _ := strings.Cut(strings.TrimSpace(l), ": ")
		switch name {
		case "h_entry":
			entry = v
		case "h_id":
			id = v
		case "call-id":
			if v == call {
				return entry, id
			}
		}
	}
	k.t.Fatalf("no dialog of %s in dlg.list", call)
	return "", ""
}

// endDialog ends call's dialog by RPC, as the executor's end-calls does.
func (k *g2) endDialog(call string) {
	k.t.Helper()
	entry, id := k.dialog(call)
	k.kamcmd("dlg.end_dlg", entry, id)
}
