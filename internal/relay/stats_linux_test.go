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
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// statsLine is epoch's ReportStats before a journal record or an ended call.
const statsLine = `{"v":2,"op":"ReportStats","epoch":"` + epoch + `","stats":{"rtp":{}}}` + "\n"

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
	conn, r := acceptRaw(t, l)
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
	conn, r := acceptRaw(t, l)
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

// The figures in RTPengine's reply to a call's delete reach the node.
func TestReportStatsRTP(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "delete": deleteReply(ssrcReported + ssrcSilent)})
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, discard, eg.deadline, eg.handle) }()
	ask(t, k, g, string(encodeNG("k1", testOffer)))
	ask(t, k, g, string(encodeNG("k2", withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2"))))

	c, l := rawNode(t, 2)
	st := &statsReporter{c: c, g: eg, epoch: testEpoch, log: discard}
	go st.report(t.Context())
	conn, r := acceptRaw(t, l)
	line := answer(t, conn, r, authority.OK)
	if want := `,"rtp":{"packets":110,"lost":7,"jitterMs":10,"jitterReports":4}}}` + "\n"; !strings.HasSuffix(line, want) {
		t.Errorf("request %q, want it to end in %q", line, want)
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
			conn, r := acceptRaw(t, l)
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
				conn, r = acceptRaw(t, l)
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

// Serve reports the gate's totals before ReportDraining and before
// ReportDrainComplete. A node without the op refuses it with no op and
// gets no more; one that does not answer the first lets it time out. The
// relay then drains over a new connection.
func TestServeReportsStats(t *testing.T) {
	old := statsTimeout
	t.Cleanup(func() { statsTimeout = old })
	for _, node := range []string{"new", "old", "silent"} {
		if node == "silent" {
			// Long enough for the answer to its second report.
			statsTimeout = time.Second
		}
		c, l := rawNode(t, 2)
		authorized := call(c, authority.Request{Op: authority.OpAuthorizeStart})
		conn, r := acceptRaw(t, l)
		answer(t, conn, r, authority.OK)
		if err := <-authorized; err != nil {
			t.Fatal(err)
		}
		_, done := serveGate(t, t.Context(), c, demoEndpoint(t), udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), io.Discard)
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		answer(t, conn, r, authority.OK)
		answer(t, conn, r, authority.OK, drainRequest(30000))
		if line, err := r.ReadString('\n'); line != statsLine {
			t.Fatalf("%s node: request %q, %v; want ReportStats", node, line, err)
		}
		switch node {
		case "new":
			_, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReportStats, Result: authority.OK}))
			if err != nil {
				t.Fatal(err)
			}
		case "old":
			_, err := conn.Write(authority.EncodeReply(authority.Reply{V: 1, Result: authority.BadRequest, Detail: `unknown op "ReportStats"`}))
			if err != nil {
				t.Fatal(err)
			}
		}
		if node != "new" {
			// Well within RequestTimeout, which bounds a request without statsTimeout.
			if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, r = acceptRaw(t, l)
			if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		if line := answer(t, conn, r, authority.OK); line != drainingLine {
			t.Fatalf("%s node: request %q, want ReportDraining", node, line)
		}
		if node != "old" {
			if line := answer(t, conn, r, authority.OK); !strings.Contains(line, `"op":"ReportStats"`) {
				t.Fatalf("%s node: request %q after ReportDraining, want ReportStats", node, line)
			}
		}
		if line := answer(t, conn, r, authority.OK); line != drainedLine {
			t.Fatalf("%s node: request %q, want ReportDrainComplete", node, line)
		}
		if err := receive(t, done); err != nil {
			t.Errorf("%s node: Serve: %v", node, err)
		}
	}
}

// A draining relay reports its gate's totals every statsEvery, and once
// more after the seal, with a delete answered during the drain. It logs the
// open calls every drainLogEvery.
func TestServeReportsStatsInDrain(t *testing.T) {
	oldStats, oldLog := statsEvery, drainLogEvery
	t.Cleanup(func() { statsEvery, drainLogEvery = oldStats, oldLog })
	statsEvery, drainLogEvery = 10*time.Millisecond, 2*time.Second
	c, l := rawNode(t, 2)
	authorized := call(c, authority.Request{Op: authority.OpAuthorizeStart})
	conn, r := acceptRaw(t, l)
	answer(t, conn, r, authority.OK)
	if err := <-authorized; err != nil {
		t.Fatal(err)
	}
	g, j := udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20)
	var log syncBuffer
	_, done := serveGate(t, t.Context(), c, demoEndpoint(t), g, j, &log)
	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	next := func() (req authority.Request) {
		if err := json.Unmarshal([]byte(answer(t, conn, r, authority.OK)), &req); err != nil {
			t.Fatal(err)
		}
		return req
	}
	next()
	next()
	offer := withKey(testOffer, "dra-relay-epoch", epoch)
	send(t, g, offer)
	for next().Stats.Writes != 2 {
	}
	// The drain cancels this report, and with it the connection.
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
		t.Fatal(err)
	}
	if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, r = acceptRaw(t, l)
	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for next().Op != authority.OpReportDraining {
	}
	// The open call holds the barrier.
	if req := next(); req.Op != authority.OpReportStats {
		t.Fatalf("request %+v while draining, want ReportStats", req)
	}
	// A report comes each barrierPoll, and a line with every second one.
	line := regexp.MustCompile(`time=(\S+) level=INFO msg="waiting for calls to end" epoch=` + epoch + ` calls=1 unanswered=1\n`)
	var lines [][]string
	for n := 0; len(lines) < 2; n++ {
		if n == 10 {
			t.Fatalf("no two lines %s in %d reports, log:\n%s", line, n, log.String())
		}
		next()
		lines = line.FindAllStringSubmatch(log.String(), 2)
	}
	first, err1 := time.Parse(time.RFC3339, lines[0][1])
	second, err2 := time.Parse(time.RFC3339, lines[1][1])
	if gap := second.Sub(first); err1 != nil || err2 != nil || gap < drainLogEvery-barrierPoll/2 {
		t.Errorf("lines %v apart (%v, %v), want %v", gap, err1, err2, drainLogEvery)
	}
	send(t, g, withKey(withKey(offer, "command", "delete"), "dra-request-id", "r2"))
	var last authority.Request
	for req := next(); req.Op != authority.OpReportDrainComplete; req = next() {
		last = req
	}
	if err := receive(t, done); err != nil {
		t.Errorf("Serve: %v", err)
	}
	// The offer's and the delete's request and reply, and the seal.
	if s := j.Stats(); s.Writes != 5 || last.Stats.Writes != s.Writes {
		t.Errorf("last report %+v, journal %+v; want 5 writes in both", last, s)
	}
}

// A Serving relay reports its gate's totals every statsEvery.
func TestServeReportsStatsWhileServing(t *testing.T) {
	old := statsEvery
	t.Cleanup(func() { statsEvery = old })
	statsEvery = 10 * time.Millisecond
	c, l := rawNode(t, 2)
	authorized := call(c, authority.Request{Op: authority.OpAuthorizeStart})
	conn, r := acceptRaw(t, l)
	answer(t, conn, r, authority.OK)
	if err := <-authorized; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := serveGate(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{confirmLine, readyLine, statsLine, statsLine} {
		if line := answer(t, conn, r, authority.OK); line != want {
			t.Fatalf("request %q, want %q", line, want)
		}
	}
	cancel()
	if err := receive(t, done); err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// A drain request and SIGTERM close admission while the node leaves a
// report unanswered, and the drain then goes on over a new connection.
func TestReportDoesNotDelayClose(t *testing.T) {
	oldEvery, oldTimeout := statsEvery, statsTimeout
	t.Cleanup(func() { statsEvery, statsTimeout = oldEvery, oldTimeout })
	statsEvery, statsTimeout = 10*time.Millisecond, time.Minute
	for _, cause := range []string{"drain request", "SIGTERM"} {
		t.Run(cause, func(t *testing.T) {
			c, l := rawNode(t, 2)
			authorized := call(c, authority.Request{Op: authority.OpAuthorizeStart})
			conn, r := acceptRaw(t, l)
			answer(t, conn, r, authority.OK)
			if err := <-authorized; err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var log syncBuffer
			_, done := serveGrace(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), rStop+time.Minute, &log)
			if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			answer(t, conn, r, authority.OK)
			answer(t, conn, r, authority.OK)
			if line, err := r.ReadString('\n'); line != statsLine {
				t.Fatalf("request %q, %v; want ReportStats", line, err)
			}
			if cause == "SIGTERM" {
				cancel()
			} else if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(5 * time.Second); !strings.Contains(log.String(), "admission closed"); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("admission still open 5 s later")
				}
			}
			if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, r = acceptRaw(t, l)
			// The report after the seal has the journal's times.
			for _, want := range []string{statsLine, drainingLine, `{"v":2,"op":"ReportStats",`, drainedLine} {
				if line := answer(t, conn, r, authority.OK); !strings.HasPrefix(line, want) {
					t.Fatalf("request %q, want %q", line, want)
				}
			}
			if err := receive(t, done); err != nil {
				t.Errorf("Serve: %v", err)
			}
		})
	}
}

// stop returns once the report under way has ended: Call has then dropped
// the connection of a report without a reply.
func TestStatsStopWaits(t *testing.T) {
	old := statsEvery
	t.Cleanup(func() { statsEvery = old })
	statsEvery = 10 * time.Millisecond
	gateSide, _ := net.Pipe()
	c, l := rawNode(t, 2)
	st := &statsReporter{c: c, g: testEpochGate(t, gateSide), epoch: testEpoch, log: discard}
	st.start(t.Context())
	_, r := acceptRaw(t, l)
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	st.stop()
	if !c.mu.TryLock() {
		t.Fatal("a report still runs after stop")
	}
	defer c.mu.Unlock()
	if c.conn != nil {
		t.Error("the connection of the canceled report is still in use")
	}
}

// A request whose outcome is unknown because RTPengine failed ends the
// relay; the node still gets it, in a report before Serve returns. The
// gate's socket is closed by then. A ReadyToRegister that still waits for
// its reply is canceled, and the report then comes over a new connection.
func TestServeReportsStatsAtEnd(t *testing.T) {
	old := statsEvery
	t.Cleanup(func() { statsEvery = old })
	statsEvery = time.Hour
	t.Setenv("RELAY_FAKE_HANGUP", "1")
	for _, state := range []string{"Serving", "ReadyToRegister unanswered"} {
		t.Run(state, func(t *testing.T) {
			c, l := rawNode(t, 2)
			authorized := call(c, authority.Request{Op: authority.OpAuthorizeStart})
			conn, r := acceptRaw(t, l)
			answer(t, conn, r, authority.OK)
			if err := <-authorized; err != nil {
				t.Fatal(err)
			}
			g := udp(t)
			_, done := serveGate(t, t.Context(), c, demoEndpoint(t), g, newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), io.Discard)
			end := time.Now().Add(10 * time.Second)
			if err := errors.Join(conn.SetReadDeadline(end), l.SetDeadline(end)); err != nil {
				t.Fatal(err)
			}
			answer(t, conn, r, authority.OK)
			offer := withKey(testOffer, "dra-relay-epoch", epoch)
			if state == "Serving" {
				answer(t, conn, r, authority.OK)
				func() {
					// A Call holds c.mu until it has its reply.
					c.mu.Lock()
					defer c.mu.Unlock()
					send(t, g, offer)
				}()
			} else {
				if line, err := r.ReadString('\n'); line != readyLine {
					t.Fatalf("request %q, %v; want ReadyToRegister", line, err)
				}
				send(t, g, offer)
				conn, r = acceptRaw(t, l)
				if err := conn.SetReadDeadline(end); err != nil {
					t.Fatal(err)
				}
			}
			line, err := r.ReadString('\n')
			if !strings.Contains(line, `"op":"ReportStats"`) || !strings.Contains(line, `"unknown":1`) {
				t.Errorf("request %q, %v; want ReportStats with 1 unknown outcome", line, err)
			}
			if err := g.SetDeadline(time.Time{}); !errors.Is(err, net.ErrClosed) {
				t.Errorf("the gate's socket during the last report: %v, want %v", err, net.ErrClosed)
			}
			if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReportStats, Result: authority.OK})); err != nil {
				t.Fatal(err)
			}
			if err := receive(t, done); err == nil {
				t.Error("Serve: no error after RTPengine hung up")
			}
		})
	}
}

// A drain that the reserve point cuts short ends without a report: the
// time left is for the relay's stop.
func TestReservePointReportsNoStats(t *testing.T) {
	old := statsEvery
	t.Cleanup(func() { statsEvery = old })
	statsEvery = time.Hour
	c, l := rawNode(t, 2)
	authorized := call(c, authority.Request{Op: authority.OpAuthorizeStart})
	conn, r := acceptRaw(t, l)
	answer(t, conn, r, authority.OK)
	if err := <-authorized; err != nil {
		t.Fatal(err)
	}
	g := udp(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := serveGrace(t, ctx, c, demoEndpoint(t), g, newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), rStop+time.Second, io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	// The call stays open, so the drain cannot end.
	ask(t, udp(t), g, string(encodeNG("k1", withKey(testOffer, "dra-relay-epoch", epoch))))
	cancel()
	for _, op := range []string{authority.OpReportStats, authority.OpReportDraining} {
		if line := answer(t, conn, r, authority.OK); !strings.Contains(line, `"op":"`+op+`"`) {
			t.Fatalf("request %q, want %s", line, op)
		}
	}
	if err := receive(t, done); !errors.Is(err, errDrainIncomplete) {
		t.Errorf("Serve: %v, want drain incomplete", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); err == nil {
		t.Errorf("request %q past the reserve point, want none", line)
	}
}
