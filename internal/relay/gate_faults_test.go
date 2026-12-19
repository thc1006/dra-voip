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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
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

// waitHit waits up to 5 s for dir's fault-hits.log to have n lines.
func waitHit(t *testing.T, dir string, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); len(hitLines(t, dir)) < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("hits %q, want %d", hitLines(t, dir), n)
		}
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
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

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
	eg.deadline = testDeadline
	read := make(chan time.Time, 4)
	go func() {
		_ = serveNG(g, eg.backend.log, eg.deadline, func(req *ngRequest) error {
			read <- req.at
			return eg.handle(req)
		})
	}()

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
	released := time.Now()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if reply, want := readReply(t, k), refusal("k3", "admission closed: the relay drains"); reply != want {
		t.Errorf("held offer: reply %q, want %q", reply, want)
	}
	// The backend's deadline counts from the read time too.
	receive(t, read)
	receive(t, read)
	if at := receive(t, read); at.Before(released) {
		t.Errorf("held offer read at %v, before its release at %v", at, released)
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
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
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
