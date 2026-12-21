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
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
)

// A termination record whose sync fails is part of the relay's error.
func TestServeTerminationSyncFails(t *testing.T) {
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	faults := `[{"point":"` + fault.JournalSync + `","action":"error","count":1,"errno":5}]`
	if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, conn, r := authorized(t)
	starts, done := serveGate(t, t.Context(), c, demoEndpoint(t), udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	// Nothing synced the journal before the termination.
	pid, _ := strconv.Atoi(strings.Fields(started(t, starts)[0])[0])
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, done); err == nil || !strings.HasPrefix(err.Error(), "rtpengine exited") || !strings.Contains(err.Error(), "termination record: journal: ") {
		t.Errorf("Serve: %v, want RTPengine's exit and the failed record", err)
	}
}

// A drain held before admission closes leaves the gate open: a new call
// is still forwarded and ReportDraining waits for the release.
func TestDrainPausedBeforeClose(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.DrainBeforeClose+`", "action": "pause", "file": "`+release+`", "count": 1}]`)
	offer := withKey(testOffer, "dra-relay-epoch", epoch)
	c, _, conn, r := authorized(t)
	g, k := udp(t), udp(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log syncBuffer
	_, done := serveGate(t, ctx, c, demoEndpoint(t), g, newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), &log)
	for _, want := range []string{confirmLine, readyLine} {
		if line := answer(t, conn, r, authority.OK); line != want {
			t.Fatalf("request %q, want %q", line, want)
		}
	}
	if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
		t.Fatal(err)
	}
	waitHit(t, dir, 1)
	if reply := ask(t, k, g, string(encodeNG("k1", offer))); reply != "k1 d6:result4:ponge" {
		t.Errorf("new call while the drain is held: reply %q", reply)
	}
	if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("request %q, %v while the drain is held, want none", line, err)
	}
	if strings.Contains(log.String(), "drain requested") {
		t.Errorf("drain requested before the release:\n%s", log.String())
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); line != drainingLine {
		t.Fatalf("request %q, %v after the release, want ReportDraining", line, err)
	}
	if !strings.Contains(log.String(), "drain requested") {
		t.Errorf("no drain requested after the release:\n%s", log.String())
	}
	second := withKey(withKey(offer, "call-id", "c2"), "dra-request-id", "r2")
	if reply, want := ask(t, k, g, string(encodeNG("k2", second))), refusal("k2", "admission closed: the relay drains"); reply != want {
		t.Errorf("new call after the release: reply %q, want %q", reply, want)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// A close that waits for a held offer logs the time it closed, after the
// release, and a wait that covers the hold.
func TestCloseLoggedAfterHeldOffer(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.GateOfferAdmitted+`", "action": "pause", "file": "`+release+`", "count": 1}]`)
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	pipeBackend(t, backend, make(chan string, 4))
	eg := testEpochGate(t, gateSide)
	runGate(t, g, eg, nil)

	if _, err := k.WriteTo(encodeNG("k1", testOffer), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	waitHit(t, dir, 1)
	var buf bytes.Buffer
	began := time.Now()
	closed := make(chan struct{})
	go func() {
		closeLogged(eg, testEpoch, slog.New(slog.NewTextHandler(&buf, nil)))
		close(closed)
	}()
	<-time.After(200 * time.Millisecond)
	released := time.Now()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	receive(t, closed)

	m := regexp.MustCompile(` waited=(\S+) at=(\S+)\n`).FindStringSubmatch(buf.String())
	if m == nil {
		t.Fatalf("log without waited and at:\n%s", buf.String())
	}
	waited, err := time.ParseDuration(m[1])
	if err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, m[2])
	if err != nil {
		t.Fatal(err)
	}
	// at has whole microseconds.
	start := at.Add(-waited)
	if at.Before(released.Truncate(time.Microsecond)) {
		t.Errorf("at %v, before the release at %v", at, released)
	}
	if start.Before(began.Add(-time.Microsecond)) || start.After(released.Add(time.Microsecond)) {
		t.Errorf("waited %v from %v, want a start between %v and the release at %v", waited, start, began, released)
	}
}

// A hold at relay/before-child comes after ConfirmStart's OK and keeps
// RTPengine from starting until its release.
func TestBeforeChildHold(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := arm(t, `[{"point": "`+fault.RelayBeforeChild+`", "action": "pause", "file": "`+release+`", "count": 1}]`)
	c, _, conn, r := authorized(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serve(t, ctx, c, demoEndpoint(t), io.Discard)
	if line := answer(t, conn, r, authority.OK); line != confirmLine {
		t.Fatalf("request %q, want %q", line, confirmLine)
	}
	waitHit(t, dir, 1)
	if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("request %q, %v while held, want none", line, err)
	}
	if s := started(t, starts); len(s) != 0 {
		t.Fatalf("RTPengine started while held: %q", s)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line := answer(t, conn, r, authority.OK); line != readyLine {
		t.Fatalf("request %q after the release, want %q", line, readyLine)
	}
	if s := started(t, starts); len(s) != 1 {
		t.Errorf("RTPengine starts %q after the release, want one", s)
	}
	cancel()
	if err := receive(t, done); err != nil {
		t.Errorf("Serve: %v", err)
	}
}
