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
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// A request that RTPengine never answers reaches the node as one unknown
// outcome in the gate's totals.
func TestReportStatsUnknown(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	go func() { _, _ = io.Copy(io.Discard, backend) }()
	eg := testEpochGate(t, gateSide)
	eg.deadline, eg.drain = testDeadline, testDeadline
	done := make(chan error, 1)
	go func() { done <- serveNG(g, discard, eg.deadline, eg.handle) }()
	if reply := ask(t, k, g, string(encodeNG("k1", testOffer))); !strings.Contains(reply, "outcome unknown") {
		t.Errorf("offer: reply %q, want an unknown outcome", reply)
	}
	if err := receive(t, done); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("serveNG: %v, want %v", err, os.ErrDeadlineExceeded)
	}
	// Without this one the journal has as many syncs as writes.
	if err := eg.journal.Sync(); err != nil {
		t.Fatal(err)
	}

	c, l := rawNode(t, 2)
	st := &statsReporter{c: c, g: eg, epoch: testEpoch, log: discard}
	reported := make(chan struct{})
	go func() { st.report(t.Context()); close(reported) }()
	conn, r := accept(t, l)
	var req authority.Request
	if err := json.Unmarshal([]byte(answer(t, conn, r, authority.OK)), &req); err != nil {
		t.Fatal(err)
	}
	<-reported
	js, s := eg.journal.Stats(), req.Stats
	if req.Op != authority.OpReportStats || req.Epoch != testEpoch || s.Unknown != 1 || s.Writes == s.Syncs || s.Writes != js.Writes || s.Syncs != js.Syncs ||
		s.WriteNs == 0 || s.SyncNs == 0 || s.WriteNs != uint64(js.WriteTime) || s.SyncNs != uint64(js.SyncTime) {
		t.Errorf("request %+v, journal %+v; want ReportStats of %s with 1 unknown outcome and the journal's writes and syncs", req, js, testEpoch)
	}
}

// The totals may be read while the gate has requests: the race detector
// sees a read outside the gate's lock.
func TestStatsRace(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, discard, eg.deadline, eg.handle) }()
	stop, read := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(read)
		for {
			select {
			case <-stop:
				return
			default:
				eg.stats()
			}
		}
	}()
	for i := range 20 {
		req := withKey(withKey(testOffer, "call-id", "c"+strconv.Itoa(i)), "dra-request-id", "r"+strconv.Itoa(i))
		ask(t, k, g, string(encodeNG("k1", req)))
	}
	close(stop)
	<-read
}

// A report that waited for the gate longer than statsTimeout still has
// all of it for the node, and keeps the connection.
func TestReportStatsBusyGate(t *testing.T) {
	old := statsTimeout
	t.Cleanup(func() { statsTimeout = old })
	statsTimeout = time.Second
	gateSide, _ := net.Pipe()
	eg := testEpochGate(t, gateSide)
	c, l := rawNode(t, 2)
	first := call(c, authority.Request{Op: authority.OpReportStats, Epoch: testEpoch})
	conn, r := accept(t, l)
	answer(t, conn, r, authority.OK)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	st := &statsReporter{c: c, g: eg, epoch: testEpoch, log: discard}
	eg.mu.Lock()
	go st.report(t.Context())
	time.Sleep(statsTimeout + 100*time.Millisecond)
	eg.mu.Unlock()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line := answer(t, conn, r, authority.OK); !strings.Contains(line, `"op":"ReportStats"`) {
		t.Errorf("request %q, want ReportStats", line)
	}
}

// A node that refuses ReportStats, as one that does not know the op does
// with BadRequest and no op, gets no more; one that is only unavailable,
// or closes the connection without a reply, gets the next report. An
// empty reply stands for the close.
func TestReportStatsRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply authority.Reply
		again bool
	}{
		{"OK", authority.Reply{V: 2, Op: authority.OpReportStats, Result: authority.OK}, true},
		{"Unavailable", authority.Reply{V: 2, Op: authority.OpReportStats, Result: authority.Unavailable}, true},
		{"BadRequest", authority.Reply{V: 2, Op: authority.OpReportStats, Result: authority.BadRequest}, false},
		{"node without the op", authority.Reply{V: 1, Result: authority.BadRequest, Detail: `unknown op "ReportStats"`}, false},
		{"connection closed", authority.Reply{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateSide, _ := net.Pipe()
			c, l := rawNode(t, 2)
			st := &statsReporter{c: c, g: testEpochGate(t, gateSide), epoch: testEpoch, log: discard}
			reported := make(chan struct{})
			go func() { st.report(t.Context()); close(reported) }()
			conn, r := accept(t, l)
			if _, err := r.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			if tc.reply.Result == "" {
				_ = conn.Close()
			} else if _, err := conn.Write(authority.EncodeReply(tc.reply)); err != nil {
				t.Fatal(err)
			}
			<-reported
			reported = make(chan struct{})
			go func() { st.report(t.Context()); close(reported) }()
			if tc.reply.Result == "" {
				if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				conn, r = accept(t, l)
			}
			if tc.again {
				if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				if line := answer(t, conn, r, authority.OK); !strings.Contains(line, `"op":"ReportStats"`) {
					t.Errorf("second request %q, want ReportStats", line)
				}
				<-reported
				return
			}
			<-reported
			if err := conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if line, err := r.ReadString('\n'); err == nil {
				t.Errorf("request %q after the refusal", line)
			}
			if err := l.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if _, err := l.AcceptUnix(); err == nil {
				t.Error("a connection after the refusal")
			}
		})
	}
}
