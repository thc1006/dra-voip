//go:build dravoip_faults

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
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
)

// arm points fault.Dir at a new directory with faults.json and returns it.
func arm(t *testing.T, faults string) string {
	t.Helper()
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	return fault.Dir
}

// runGate runs serveNG for eg on g with handle, eg.handle if nil. It
// returns a wait for serveNG's result. When the test ends, g and the
// backend connection are closed and serveNG is waited for, before arm
// restores fault.Dir and before the journal is closed.
func runGate(t *testing.T, g *net.UDPConn, eg *epochGate, handle func(*ngRequest) error) func() error {
	t.Helper()
	if handle == nil {
		handle = eg.handle
	}
	log, deadline := eg.backend.log, eg.deadline
	ended := make(chan struct{})
	var err error
	go func() {
		err = serveNG(g, log, deadline, handle)
		close(ended)
	}()
	t.Cleanup(func() {
		_ = g.Close()
		if eg.backend.conn != nil {
			_ = eg.backend.conn.Close()
		}
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Error("serveNG still runs 10 s after the test")
		}
	})
	return func() error {
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("serveNG did not end within 5s")
		}
		return err
	}
}

// hitLines returns the lines of dir's fault-hits.log.
func hitLines(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// readReply returns the next datagram that k gets within 5 s.
func readReply(t *testing.T, k *net.UDPConn) string {
	t.Helper()
	if err := k.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := k.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	return string(buf[:n])
}

// journaledGate is testEpochGate on conn, with its journal at the path it returns.
func journaledGate(t *testing.T, conn net.Conn) (*epochGate, string) {
	t.Helper()
	eg := testEpochGate(t, conn)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	eg.journal = j
	return eg, path
}

// kinds returns the kinds of the records in the journal at path.
func kinds(t *testing.T, path string) []journal.Kind {
	t.Helper()
	rs, err := journal.Records(path)
	if err != nil {
		t.Fatal(err)
	}
	var k []journal.Kind
	for _, r := range rs {
		k = append(k, r.Kind)
	}
	return k
}

// waitHit waits up to 5 s for dir's fault-hits.log to have n lines.
func waitHit(t *testing.T, dir string, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); len(hitLines(t, dir)) < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("hits %q, want %d", hitLines(t, dir), n)
		}
	}
}

// stallReply sends offer c1 from k to a gate at g, and with command answer
// its answer too. It returns the command's datagram once the write of the
// record of RTPengine's reply to it is held, and what ends the hold.
func stallReply(t *testing.T, command string) (g, k *net.UDPConn, msg []byte, release func()) {
	t.Helper()
	dir := arm(t, "[]")
	file := filepath.Join(dir, "release")
	g, k = udp(t), udp(t)
	gateSide, backend := net.Pipe()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, err := backend.Read(buf)
			if err != nil {
				return
			}
			cookie, req, _ := strings.Cut(string(buf[:n]), " ")
			if strings.Contains(req, "command"+strconv.Itoa(len(command))+":"+command) {
				if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(`[{"point": "`+fault.JournalWrite+`", "action": "pause", "file": "`+file+`", "count": 1}]`), 0o600); err != nil {
					t.Error(err)
				}
			}
			if _, err := backend.Write([]byte(cookie + " " + okReply)); err != nil {
				return
			}
		}
	}()
	eg := testEpochGate(t, gateSide)
	eg.deadline = time.Second
	runGate(t, g, eg, nil)
	msg = encodeNG("k1", testOffer)
	if command == "answer" {
		if reply := ask(t, k, g, string(msg)); reply != "k1 "+okReply {
			t.Fatalf("offer: reply %q", reply)
		}
		msg = encodeNG("k2", withKey(withKey(withKey(testOffer, "command", "answer"), "to-tag", "t1"), "dra-request-id", "r2"))
	}
	sendTo(t, k, g, msg)
	waitHit(t, dir, 1)
	return g, k, msg, func() {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func sendTo(t *testing.T, from, gate *net.UDPConn, msg []byte) {
	t.Helper()
	if _, err := from.WriteTo(msg, gate.LocalAddr()); err != nil {
		t.Fatal(err)
	}
}

const okReply = "d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"

const notSent = "NG request not sent within 1s"

// Kamailio sends a request again while the gate records RTPengine's reply:
// it gets that reply and no error. The ping, read after the copy, shows that
// the copy's own deadline would have passed.
func TestCopyWhileReplyRecorded(t *testing.T) {
	for _, command := range []string{"offer", "answer"} {
		t.Run(command, func(t *testing.T) {
			g, k, msg, release := stallReply(t, command)
			sendTo(t, k, g, msg)
			if reply, want := ask(t, k, g, "k3 d7:command4:pinge"), refusal("k3", notSent); reply != want {
				t.Errorf("before the record was written: reply %q, want %q", reply, want)
			}
			release()
			want := string(msg[:2]) + " " + okReply
			if reply := readReply(t, k); reply != want {
				t.Errorf("reply %q, want %q", reply, want)
			}
			if reply := ask(t, k, g, string(msg)); reply != want {
				t.Errorf("copy after the reply: reply %q, want %q", reply, want)
			}
		})
	}
}

// Another body under the cookie of a request that is not over, or its
// datagram from another socket, is a request of its own.
func TestNoCopyWhileReplyRecorded(t *testing.T) {
	g, k, msg, release := stallReply(t, "offer")
	defer release()
	if reply, want := ask(t, k, g, "k1 d7:command4:pinge"), refusal("k1", notSent); reply != want {
		t.Errorf("another body: reply %q, want %q", reply, want)
	}
	if reply, want := ask(t, udp(t), g, string(msg)), refusal("k1", notSent); reply != want {
		t.Errorf("another socket: reply %q, want %q", reply, want)
	}
}

// A copy of an offer that passed its deadline in the queue is a new attempt.
func TestCopyAfterDeadline(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.GateOfferAdmitted+`", "action": "pause", "file": "`+release+`", "count": 1}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	eg.deadline = time.Second
	runGate(t, g, eg, nil)
	sendTo(t, udp(t), g, encodeNG("k1", testOffer))
	waitHit(t, dir, 1)
	msg := string(encodeNG("k2", withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")))
	if reply, want := ask(t, k, g, msg), refusal("k2", notSent); reply != want {
		t.Fatalf("queued offer: reply %q, want %q", reply, want)
	}
	sendTo(t, k, g, []byte(msg))
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if reply := readReply(t, k); reply != "k2 "+okReply {
		t.Errorf("copy: reply %q, want %q", reply, "k2 "+okReply)
	}
}

// A first offer held at gate/offer-admitted holds the gate's lock, so
// closing admission waits for the offer to be sent and answered.
func TestOfferAdmittedHold(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.GateOfferAdmitted+`", "action": "pause", "file": "`+release+`", "count": 2}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	runGate(t, g, eg, nil)

	if _, err := k.WriteTo(encodeNG("k1", testOffer), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	waitHit(t, dir, 1)
	closed := make(chan struct{})
	go func() {
		eg.closeAdmission()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("closeAdmission returned while the offer was held")
	case sent := <-got:
		t.Fatalf("backend got %q while the offer was held", sent)
	case <-time.After(200 * time.Millisecond):
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	receive(t, closed)
	// The lock was held until the reply: the offer was sent before.
	if len(got) != 1 {
		t.Fatalf("backend got %d requests when closeAdmission returned, want 1", len(got))
	}
	if sent := <-got; !strings.HasPrefix(sent, testEpoch+"-1 d7:command5:offer7:call-id2:c1") {
		t.Errorf("backend got %q, want c1's offer", sent)
	}
	ok := "d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	if reply := readReply(t, k); reply != "k1 "+ok {
		t.Errorf("held offer: reply %q", reply)
	}
	second := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")
	if reply, want := ask(t, k, g, string(encodeNG("k2", second))), refusal("k2", "admission closed: the relay drains"); reply != want {
		t.Errorf("new call: reply %q, want %q", reply, want)
	}
	answer := withKey(withKey(withKey(testOffer, "command", "answer"), "to-tag", "t1"), "dra-request-id", "r3")
	if reply := ask(t, k, g, string(encodeNG("k3", answer))); reply != "k3 "+ok {
		t.Errorf("answer: reply %q", reply)
	}
	if hits, want := hitLines(t, dir), []string{fault.GateOfferAdmitted + " pause"}; !slices.Equal(hits, want) {
		t.Errorf("hits %q, want %q", hits, want)
	}
}

// A first offer held at gate/offer-before-exchange is on disk in the
// journal, and RTPengine gets it only after the release. journal/sync's
// line shows the Request was synced before the hold.
func TestOfferBeforeExchangeHold(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.JournalSync+`", "action": "delay", "delay": "1ms", "count": 1},
		{"point": "`+fault.GateOfferBeforeExchange+`", "call": "c1", "action": "pause", "file": "`+release+`", "count": 2}]`)
	held := []string{fault.JournalSync + " delay", fault.GateOfferBeforeExchange + " pause"}
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg, path := journaledGate(t, gateSide)
	eg.deadline = time.Minute
	runGate(t, g, eg, nil)

	if _, err := k.WriteTo(encodeNG("k1", testOffer), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	waitHit(t, dir, 2)
	if hits := hitLines(t, dir); !slices.Equal(hits, held) {
		t.Errorf("hits while held %q, want %q", hits, held)
	}
	if kinds := kinds(t, path); !slices.Equal(kinds, []journal.Kind{journal.Request}) {
		t.Errorf("journal kinds while held %v, want [Request]", kinds)
	}
	select {
	case sent := <-got:
		t.Fatalf("backend got %q while the offer was held", sent)
	case <-time.After(200 * time.Millisecond):
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ok := "d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	if reply := readReply(t, k); reply != "k1 "+ok {
		t.Errorf("held offer: reply %q", reply)
	}
	if sent := receive(t, got); !strings.Contains(sent, "offer7:call-id2:c1") {
		t.Errorf("backend got %q, want c1's offer", sent)
	}
	// The entry has a count left, but c1's next offer is not a first offer.
	reoffer := withKey(testOffer, "dra-request-id", "r2")
	if reply := ask(t, k, g, string(encodeNG("k2", reoffer))); reply != "k2 "+ok {
		t.Errorf("c1's second offer: reply %q", reply)
	}
	if hits := hitLines(t, dir); !slices.Equal(hits, held) {
		t.Errorf("hits %q, want %q", hits, held)
	}
}

// A request held at gate/request-read has not started its deadline, so
// once released it meets the admission check that closed meanwhile.
func TestRequestReadHold(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.GateRequestRead+`", "command": "offer", "call": "c1", "action": "pause", "file": "`+release+`", "count": 1}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	wait := runGate(t, g, eg, nil)

	ping := dict{{"command", "ping"}}
	if reply := ask(t, k, g, string(encodeNG("k1", ping))); reply != "k1 d6:result4:ponge" {
		t.Errorf("ping: reply %q", reply)
	}
	other := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")
	if reply := ask(t, k, g, string(encodeNG("k2", other))); reply != "k2 d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne" {
		t.Errorf("offer of c2: reply %q", reply)
	}
	receive(t, got)
	if hits := hitLines(t, dir); hits != nil {
		t.Fatalf("hits %q before c1's offer", hits)
	}
	// Only c1's offer is served under the short deadline.
	_ = g.Close()
	if err := wait(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline = udp(t), testDeadline
	runGate(t, g, eg, nil)
	if _, err := k.WriteTo(encodeNG("k3", testOffer), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	waitHit(t, dir, 1)
	// Held twice the deadline: had it started, Kamailio would hear now.
	if err := k.SetReadDeadline(time.Now().Add(2 * testDeadline)); err != nil {
		t.Fatal(err)
	}
	if n, err := k.Read(make([]byte, 2048)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read %d bytes, %v during the hold, want none", n, err)
	}
	eg.closeAdmission()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if reply, want := readReply(t, k), refusal("k3", "admission closed: the relay drains"); reply != want {
		t.Errorf("held offer: reply %q, want %q", reply, want)
	}
	if len(got) != 0 {
		t.Errorf("backend got %q", <-got)
	}
}

// A delay at gate/request-read longer than the deadline still gives a
// reply. A ping is held: the gate answers it itself, with no fsync.
func TestRequestReadDelay(t *testing.T) {
	dir := arm(t, `[{"point": "`+fault.GateRequestRead+`", "command": "ping", "action": "delay", "delay": "750ms", "count": 1}]`)
	g, k := udp(t), udp(t)
	eg := testEpochGate(t, nil)
	eg.deadline = ngDeadline
	runGate(t, g, eg, nil)
	start := time.Now()
	if reply := ask(t, k, g, string(encodeNG("k1", dict{{"command", "ping"}}))); reply != "k1 d6:result4:ponge" {
		t.Errorf("delayed ping: reply %q", reply)
	}
	if d := time.Since(start); d < 750*time.Millisecond {
		t.Errorf("reply after %v, want the 750ms delay", d)
	}
	if hits, want := hitLines(t, dir), []string{fault.GateRequestRead + " delay"}; !slices.Equal(hits, want) {
		t.Errorf("hits %q, want %q", hits, want)
	}
}

// A first offer's reply dropped at gate/offer-reply-lost takes the path
// of a lost reply: Kamailio hears that the outcome is unknown, and the
// gate ends at its backend deadline with the tombstone journaled.
func TestOfferReplyLost(t *testing.T) {
	dir := arm(t, `[{"point": "`+fault.GateOfferReplyLost+`", "action": "drop", "count": 1}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg, path := journaledGate(t, gateSide)
	eg.deadline, eg.drain = testDeadline, testDeadline
	start := time.Now()
	wait := runGate(t, g, eg, nil)

	if reply, want := ask(t, k, g, string(encodeNG("k1", testOffer))), refusal("k1", "no NG reply within "+testDeadline.String()+", outcome unknown"); reply != want {
		t.Errorf("reply %q, want %q", reply, want)
	}
	if err := wait(); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("gate ended with %v, want the backend deadline", err)
	}
	if d := time.Since(start); d < 2*testDeadline {
		t.Errorf("gate ended after %v, before the deadline and the drain", d)
	}
	if sent := receive(t, got); !strings.HasPrefix(sent, testEpoch+"-1 d7:command5:offer") {
		t.Errorf("backend got %q, want the offer", sent)
	}
	if got, want := kinds(t, path), []journal.Kind{journal.Request, journal.Unknown, journal.TombstoneSet}; !slices.Equal(got, want) {
		t.Errorf("journal kinds %v, want %v", got, want)
	}
	if hits, want := hitLines(t, dir), []string{fault.GateOfferReplyLost + " drop"}; !slices.Equal(hits, want) {
		t.Errorf("hits %q, want %q", hits, want)
	}
}

// A first offer's reply held at gate/offer-reply-held past the deadline
// but inside the drain is recorded late, and the gate deletes the call
// and goes on. Only the offer the filter names is held. The calls that
// must be answered in time are served under a minute's deadline, so a
// slow machine cannot fail them.
func TestOfferReplyHeld(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.GateOfferReplyHeld+`", "call": "c1", "action": "pause", "file": "`+release+`", "count": 1}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 8)
	pipeBackend(t, backend, got)
	eg, path := journaledGate(t, gateSide)
	eg.deadline, eg.drain = time.Minute, time.Minute
	wait := runGate(t, g, eg, nil)

	ok := "d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	other := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")
	if reply := ask(t, k, g, string(encodeNG("k1", other))); reply != "k1 "+ok {
		t.Errorf("c2's offer: reply %q", reply)
	}
	_ = g.Close()
	if err := wait(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	// c1's reply is held until its deadline has passed.
	g, eg.deadline = udp(t), testDeadline
	wait = runGate(t, g, eg, nil)
	if reply, want := ask(t, k, g, string(encodeNG("k2", testOffer))), refusal("k2", "no NG reply within "+testDeadline.String()+", outcome unknown"); reply != want {
		t.Errorf("c1's offer: reply %q, want %q", reply, want)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"offer7:call-id2:c2", "offer7:call-id2:c1", "delete7:call-id2:c1"} {
		if sent := receive(t, got); !strings.Contains(sent, want) {
			t.Errorf("backend got %q, want %q", sent, want)
		}
	}
	_ = g.Close()
	if err := wait(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("second loop ended with %v, want %v", err, net.ErrClosed)
	}
	// The gate went on.
	g, eg.deadline = udp(t), time.Minute
	runGate(t, g, eg, nil)
	third := withKey(withKey(testOffer, "call-id", "c3"), "dra-request-id", "r3")
	if reply := ask(t, k, g, string(encodeNG("k3", third))); reply != "k3 "+ok {
		t.Errorf("c3's offer after the held reply: reply %q", reply)
	}
	receive(t, got)
	want := []journal.Kind{journal.Request, journal.Reply,
		journal.Request, journal.Unknown, journal.Reply, journal.TombstoneSet,
		journal.Request, journal.Reply, journal.TombstoneClear,
		journal.Request, journal.Reply}
	if got := kinds(t, path); !slices.Equal(got, want) {
		t.Errorf("journal kinds %v, want %v", got, want)
	}
	if hits, want := hitLines(t, dir), []string{fault.GateOfferReplyHeld + " pause"}; !slices.Equal(hits, want) {
		t.Errorf("hits %q, want %q", hits, want)
	}
}

// The gate's own delete held at gate/own-delete-held leaves the lock
// free with the tombstone open; the next request or barrier poll after
// the release sends it, as the gate would have inline: c1's delete is
// held, c2's is not, and both end alike.
func TestOwnDeleteHeld(t *testing.T) {
	for _, step := range []string{"request", "barrier"} {
		t.Run(step, func(t *testing.T) {
			release := filepath.Join(t.TempDir(), "release")
			dir := arm(t, `[{"point": "`+fault.GateOfferReplyHeld+`", "call": "c", "action": "delay", "delay": "`+(2*testDeadline).String()+`", "count": 2},
				{"point": "`+fault.GateOwnDeleteHeld+`", "call": "c1", "action": "hold", "file": "`+release+`", "count": 1}]`)
			g, k := udp(t), udp(t)
			gateSide, backend := net.Pipe()
			ok := "d6:result2:oke"
			got := commandBackend(t, backend, map[string]string{"offer": ok, "delete": ok, "query": ok, "list": "d5:callsle6:result2:oke"})
			eg, path := journaledGate(t, gateSide)
			eg.deadline, eg.drain = testDeadline, time.Minute
			wait := runGate(t, g, eg, nil)

			unknown := "no NG reply within " + testDeadline.String() + ", outcome unknown"
			c2 := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")
			if reply, want := ask(t, k, g, string(encodeNG("k1", c2))), refusal("k1", unknown); reply != want {
				t.Fatalf("c2's offer: reply %q, want %q", reply, want)
			}
			for _, want := range []string{"offer", "delete"} {
				if d := receive(t, got); value(d, "command") != want || value(d, "call-id") != "c2" {
					t.Fatalf("backend got %v, want c2's %s", d, want)
				}
			}
			if reply, want := ask(t, k, g, string(encodeNG("k2", testOffer))), refusal("k2", unknown); reply != want {
				t.Fatalf("c1's offer: reply %q, want %q", reply, want)
			}
			receive(t, got)
			waitHit(t, dir, 3)
			closed := make(chan int, 1)
			go func() { n, _ := eg.closeAdmission(); closed <- n }()
			receive(t, closed)
			if _, _, ok, err := eg.drained(129); ok || err != nil {
				t.Fatalf("barrier with c1's tombstone open: %v, %v; want false", ok, err)
			}
			// The list misses c1, so the barrier also asks for it.
			for _, want := range []string{"list", "query"} {
				if d := receive(t, got); value(d, "command") != want {
					t.Fatalf("backend got %v, want the barrier's %s", d, want)
				}
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if step == "request" {
				// The ping is served under a minute's deadline, which a
				// loaded host does not miss.
				_ = g.Close()
				if err := wait(); !errors.Is(err, net.ErrClosed) {
					t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
				}
				g, eg.deadline = udp(t), time.Minute
				runGate(t, g, eg, nil)
				if reply := ask(t, k, g, string(encodeNG("k3", dict{{"command", "ping"}}))); reply != "k3 d6:result4:ponge" {
					t.Errorf("ping: reply %q", reply)
				}
			} else if _, _, ok, err := eg.drained(129); !ok || err != nil {
				t.Errorf("barrier after the release: %v, %v; want true", ok, err)
			}
			if d := receive(t, got); value(d, "command") != "delete" || value(d, "call-id") != "c1" {
				t.Errorf("backend got %v, want c1's delete", d)
			}
			eg.mu.Lock()
			c1, c2s := *eg.calls["c1"], *eg.calls["c2"]
			eg.mu.Unlock()
			if c1.tombstone || c1.room != c2s.room || c1.deleteRoom != c2s.deleteRoom || !accepted(c1.deleted) {
				t.Errorf("c1 %+v, want it ended as c2 %+v", c1, c2s)
			}
			rs, err := journal.Records(path)
			if err != nil {
				t.Fatal(err)
			}
			var k1, k2 []journal.Kind
			for _, r := range rs {
				switch r.CallID {
				case "c1":
					k1 = append(k1, r.Kind)
				case "c2":
					k2 = append(k2, r.Kind)
				}
			}
			if !slices.Equal(k1, k2) {
				t.Errorf("journal of c1 %v, of c2 %v; want the same", k1, k2)
			}
		})
	}
}

// heldDelete serves a gate whose own delete of c1 gate/own-delete-held
// keeps, and returns it, its socket and its backend's requests after
// c1's offer, and the file that releases the delete. After c1's offer it
// serves under a minute's deadline, which a loaded host does not miss.
func heldDelete(t *testing.T) (*epochGate, *net.UDPConn, <-chan dict, string) {
	t.Helper()
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.GateOfferReplyHeld+`", "call": "c1", "action": "delay", "delay": "`+(2*testDeadline).String()+`", "count": 1},
		{"point": "`+fault.GateOwnDeleteHeld+`", "call": "c1", "action": "hold", "file": "`+release+`", "count": 1}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	ok := "d6:result2:oke"
	got := commandBackend(t, backend, map[string]string{"offer": ok, "delete": ok})
	eg, _ := journaledGate(t, gateSide)
	eg.deadline, eg.drain = testDeadline, time.Minute
	wait := runGate(t, g, eg, nil)
	if reply, want := ask(t, k, g, string(encodeNG("k1", testOffer))), refusal("k1", "no NG reply within "+testDeadline.String()+", outcome unknown"); reply != want {
		t.Fatalf("c1's offer: reply %q, want %q", reply, want)
	}
	receive(t, got)
	waitHit(t, dir, 2)
	_ = g.Close()
	if err := wait(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline = udp(t), time.Minute
	runGate(t, g, eg, nil)
	return eg, g, got, release
}

// A kept delete is dropped once Kamailio's own delete of the call went
// first, so RTPengine gets one delete per call-id.
func TestOwnDeleteHeldAfterKamailio(t *testing.T) {
	eg, g, got, release := heldDelete(t)
	k := udp(t)
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	if reply := ask(t, k, g, string(encodeNG("k2", del))); reply != "k2 d6:result2:oke" {
		t.Errorf("Kamailio's delete: reply %q", reply)
	}
	if d := receive(t, got); value(d, "command") != "delete" {
		t.Errorf("backend got %v, want Kamailio's delete", d)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if reply := ask(t, k, g, string(encodeNG("k3", dict{{"command", "ping"}}))); reply != "k3 d6:result4:ponge" {
		t.Errorf("ping: reply %q", reply)
	}
	eg.mu.Lock()
	held, tombstone := len(eg.held), eg.calls["c1"].tombstone
	eg.mu.Unlock()
	if held != 0 || tombstone || len(got) != 0 {
		t.Errorf("after the release: %d held, tombstone %v, backend got %d more; want none", held, tombstone, len(got))
	}
}

// A kept delete is never sent after the seal. The barrier cannot pass
// with c1's tombstone open, so the test seals by hand.
func TestOwnDeleteHeldSealed(t *testing.T) {
	eg, g, got, release := heldDelete(t)
	eg.mu.Lock()
	eg.sealed = true
	eg.mu.Unlock()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if reply := ask(t, udp(t), g, string(encodeNG("k2", dict{{"command", "ping"}}))); reply != "k2 d6:result4:ponge" {
		t.Errorf("ping: reply %q", reply)
	}
	eg.mu.Lock()
	held := len(eg.held)
	eg.mu.Unlock()
	if held != 0 || len(got) != 0 {
		t.Errorf("after the release: %d held, backend got %d more; want none", held, len(got))
	}
}

// A rollback's reply held at gate/rollback-reply-held inside the deadline
// reaches Kamailio after the delay; past the deadline Kamailio gets none,
// and asked again gets RTPengine's; past the drain the gate ends. Another
// call's rollback is not held.
func TestRollbackReplyHeld(t *testing.T) {
	const delay = 3 * testDeadline
	dir := arm(t, `[{"point": "`+fault.GateRollbackReplyHeld+`", "call": "c1", "action": "delay", "delay": "`+delay.String()+`", "count": 3}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "rollback": "d11:rolled-backi1e6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	wait := runGate(t, g, eg, nil)

	rollback := func(cookie, call, id string) string {
		return string(encodeNG(cookie, withKey(withKey(testRollback, "call-id", rollbackPrefix+call), "dra-request-id", id)))
	}
	ask(t, k, g, string(encodeNG("k1", testOffer)))
	ask(t, k, g, string(encodeNG("k1", withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r3"))))
	for _, c := range []struct {
		call, id string
		held     bool
	}{{"c2", "r4", false}, {"c1", "r5", true}} {
		start := time.Now()
		if reply := ask(t, k, g, rollback("k2", c.call, c.id)); reply != "k2 d6:result2:oke" {
			t.Errorf("%s's rollback: reply %q", c.call, reply)
		}
		if took := time.Since(start); took >= delay != c.held {
			t.Errorf("%s's rollback answered in %v, held %v", c.call, took, c.held)
		}
	}
	_ = g.Close()
	if err := wait(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	// Past the deadline: no reply, then RTPengine's for the same request.
	g, eg.deadline, eg.drain = udp(t), testDeadline, time.Minute
	wait = runGate(t, g, eg, nil)
	late := rollback("k3", "c1", "r6")
	if _, err := k.WriteTo([]byte(late), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if err := k.SetReadDeadline(time.Now().Add(delay + testDeadline)); err != nil {
		t.Fatal(err)
	}
	if n, _ := k.Read(make([]byte, 2048)); n > 0 {
		t.Errorf("rollback held past its deadline got a reply")
	}
	// Asked again under a minute's deadline, which a loaded host does not
	// miss: a rollback past its deadline gets no reply at all.
	_ = g.Close()
	if err := wait(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("second loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline = udp(t), time.Minute
	wait = runGate(t, g, eg, nil)
	if reply := ask(t, k, g, late); reply != "k3 d6:result2:oke" {
		t.Errorf("rollback asked again: reply %q, want RTPengine's", reply)
	}
	_ = g.Close()
	if err := wait(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("third loop ended with %v, want %v", err, net.ErrClosed)
	}
	// Past the deadline and the drain: the gate ends, once RTPengine got
	// the rollback.
	for len(got) > 0 {
		<-got
	}
	g, eg.deadline, eg.drain = udp(t), testDeadline, testDeadline
	wait = runGate(t, g, eg, nil)
	if _, err := k.WriteTo([]byte(rollback("k4", "c1", "r7")), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if err := wait(); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("gate ended with %v, want the backend deadline", err)
	}
	select {
	case d := <-got:
		if value(d, "command") != "rollback" || value(d, "call-id") != "c1" {
			t.Errorf("RTPengine got %v, want c1's rollback", d)
		}
	case <-time.After(5 * time.Second):
		t.Error("RTPengine got no rollback before the gate ended")
	}
	want := slices.Repeat([]string{fault.GateRollbackReplyHeld + " delay"}, 3)
	if hits := hitLines(t, dir); !slices.Equal(hits, want) {
		t.Errorf("hits %q, want %q", hits, want)
	}
}

// A gate/rollback-reply-held that fails, here because it cannot log its
// hit, ends the gate with that error.
func TestRollbackReplyHeldError(t *testing.T) {
	dir := arm(t, `[{"point": "`+fault.GateRollbackReplyHeld+`", "call": "c1", "action": "delay", "delay": "0s", "count": 1}]`)
	if err := os.Mkdir(filepath.Join(dir, "fault-hits.log"), 0o700); err != nil {
		t.Fatal(err)
	}
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "rollback": "d11:rolled-backi1e6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	wait := runGate(t, g, eg, nil)

	ask(t, k, g, string(encodeNG("k1", testOffer)))
	rollback := withKey(withKey(testRollback, "call-id", rollbackPrefix+"c1"), "dra-request-id", "r2")
	if _, err := k.WriteTo(encodeNG("k2", rollback), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if err := wait(); !errors.Is(err, syscall.EISDIR) {
		t.Errorf("gate ended with %v, want %v", err, syscall.EISDIR)
	}
}
