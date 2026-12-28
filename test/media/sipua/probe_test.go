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
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func probeConn(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestProbe(t *testing.T) {
	caller, callee := probeConn(t), probeConn(t)
	var invites atomic.Int32
	p := newFakeProxy(t, map[string]*net.UDPAddr{"callee": callee.LocalAddr().(*net.UDPAddr)}, func(m Msg) string {
		if strings.HasPrefix(m.Start, "INVITE ") && invites.Add(1) <= 2 {
			return "503 Not Ready"
		}
		return ""
	})
	var out bytes.Buffer
	if err := Probe(t.Context(), caller, callee, p.addr().AddrPort(), &out); err != nil {
		t.Fatal(err)
	}
	var got []int
	for l := range bytes.Lines(out.Bytes()) {
		var a Answer
		if err := json.Unmarshal(l, &a); err != nil {
			t.Fatal(err)
		}
		if a.Sent.IsZero() || a.At.Before(a.Sent) || a.Reason == "" {
			t.Errorf("answer %+v; want the times and the reason", a)
		}
		got = append(got, a.Status)
	}
	// More INVITEs may be on their way when the first gets through.
	if len(got) < 3 || got[0] != 503 || got[1] != 503 || got[2] != 486 {
		t.Errorf("answers %v; want 503 twice, then 486", got)
	}
	acks := map[string]bool{}
	for _, m := range p.seen() {
		if strings.HasPrefix(m.Start, "ACK ") {
			acks[m.Get("call-id")] = true
		}
	}
	if len(acks) != len(got) {
		t.Errorf("%d calls acknowledged for %d answers", len(acks), len(got))
	}
}

// The first two INVITEs are sent before Kamailio runs, 4 and 5 after that.
func TestProbeDropped(t *testing.T) {
	var invites atomic.Int32
	p := newFakeProxy(t, nil, func(m Msg) string {
		if !strings.HasPrefix(m.Start, "INVITE ") {
			return ""
		}
		switch n := invites.Add(1); {
		case n == 3:
			return "503 Not Ready"
		case n >= 6:
			return "486 Busy Here"
		}
		return ""
	})
	var out bytes.Buffer
	if err := Probe(t.Context(), probeConn(t), probeConn(t), p.addr().AddrPort(), &out); err != nil {
		t.Fatal(err)
	}
	got := map[int]int{}
	for l := range bytes.Lines(out.Bytes()) {
		var a Answer
		if err := json.Unmarshal(l, &a); err != nil {
			t.Fatal(err)
		}
		got[a.N] = a.Status
	}
	// More INVITEs may be on their way when the sixth is answered.
	maps.DeleteFunc(got, func(n, _ int) bool { return n > 6 })
	if want := map[int]int{3: 503, 4: 0, 5: 0, 6: 486}; !maps.Equal(got, want) {
		t.Errorf("answers %v; want %v", got, want)
	}
}

// A context that ends once an INVITE got through is no failure.
func TestProbeEndsAfterOpen(t *testing.T) {
	caller, callee := probeConn(t), probeConn(t)
	p := newFakeProxy(t, map[string]*net.UDPAddr{"callee": callee.LocalAddr().(*net.UDPAddr)}, func(Msg) string { return "" })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The first answer ends it.
	if err := Probe(ctx, caller, callee, p.addr().AddrPort(), writerFunc(func(b []byte) (int, error) { cancel(); return len(b), nil })); err != nil {
		t.Errorf("Probe: %v; want none", err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestProbeNeverOpen(t *testing.T) {
	caller, callee := probeConn(t), probeConn(t)
	p := newFakeProxy(t, nil, func(Msg) string { return "503 Not Ready" })
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := Probe(ctx, caller, callee, p.addr().AddrPort(), io.Discard); err == nil || !strings.Contains(err.Error(), "no response but 503") {
		t.Errorf("Probe: %v; want no response but 503", err)
	}
}
