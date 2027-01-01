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
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
)

const testEpoch = "4f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"

// sdesOnly is the SDES option of g2.cfg's flag SDES-only-AES_CM_128_HMAC_SHA1_80.
const sdesOnly = "only-AES_CM_128_HMAC_SHA1_80"

// testBranch is a branch of Kamailio's tm, as g2.cfg's via-branch gives it.
const testBranch = "z9hG4bKb5a.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.1"

// withKey returns a copy of d with key set to v, or without key if v is nil.
func withKey(d dict, key string, v any) dict {
	d = slices.Clone(d)
	i := slices.IndexFunc(d, func(e entry) bool { return e.key == key })
	switch {
	case v == nil:
		return slices.Delete(d, i, i+1)
	case i < 0:
		return append(d, entry{key, v})
	}
	d[i].val = v
	return d
}

// refusal is the gate's reply under cookie to a request refused for reason.
func refusal(cookie, reason string) string {
	return string(encodeNG(cookie, errorReply(errors.New(reason))))
}

// testEpochGate returns a gate of testEpoch whose backend is conn.
func testEpochGate(t *testing.T, conn net.Conn) *epochGate {
	t.Helper()
	epoch, err := ids.ParseEpochID(testEpoch)
	if err != nil {
		t.Fatal(err)
	}
	j, err := journal.Create(filepath.Join(t.TempDir(), "journal"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	g := newEpochGate(claimUID, epoch, ngBackend{conn, bufio.NewReader(conn), slog.New(slog.NewTextHandler(io.Discard, nil))}, j)
	// A slow test machine must not turn a reply into an unknown outcome.
	g.deadline = time.Minute
	return g
}

// startEpochGate runs an epochGate on a UDP socket it returns, with a fake
// RTPengine that puts each request on got.
func startEpochGate(t *testing.T) (*net.UDPConn, chan string) {
	t.Helper()
	g := udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	return g, got
}

var testOffer = dict{{"command", "offer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"sdp", "v=0\r\n"},
	{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r1"}}

// testRollback is the query with which g2.cfg asks for a rollback of testOffer's call.
var testRollback = dict{{"command", "query"}, {"call-id", "dra-rollback:c1"}, {"from-tag", "f1"}, {"to-tag", "t1"},
	{"dra-op", "rollback"}, {"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r2"}}

func TestEpochGate(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	offer, rollback := testOffer, testRollback
	refused := func(reason string) string { return refusal("k1", reason) }
	theirs := func(claim, epoch string) string {
		return refused("claim " + claim + ", epoch " + epoch + " not this gate's")
	}
	for _, c := range []struct {
		name string
		req  any
		want string
	}{
		{"ping", dict{{"command", "ping"}}, "k1 d6:result4:ponge"},
		{"cli", withKey(offer, "command", "cli"), refused(`command "cli" not allowed`)},
		{"list", withKey(offer, "command", "list"), refused(`command "list" not allowed`)},
		{"no command", withKey(offer, "command", nil), refused(`command "" not allowed`)},
		{"rtpp-flags", withKey(offer, "rtpp-flags", "replace-origin"), refused(`key "rtpp-flags" not allowed`)},
		{"unknown dra key", withKey(offer, "dra-x", "1"), refused(`key "dra-x" not allowed`)},
		{"SDES unencrypted", withKey(offer, "SDES", []any{sdesOnly, "unencrypted_srtcp"}), refused("SDES [only-AES_CM_128_HMAC_SHA1_80 unencrypted_srtcp] not allowed")},
		{"SDES unauthenticated", withKey(offer, "SDES", []any{"UNAUTHENTICATED_SRTP"}), refused("SDES [UNAUTHENTICATED_SRTP] not allowed")},
		{"SDES off and a suite", withKey(offer, "SDES", []any{sdesOnly, "off"}), refused("SDES [only-AES_CM_128_HMAC_SHA1_80 off] not allowed")},
		{"SDES only NULL", withKey(offer, "SDES", []any{"only-NULL_HMAC_SHA1_80"}), refused("SDES [only-NULL_HMAC_SHA1_80] not allowed")},
		{"SDES only unknown", withKey(offer, "SDES", []any{"only-BOGUS"}), refused("SDES [only-BOGUS] not allowed")},
		{"SDES no strong", withKey(offer, "SDES", []any{"no-AES_CM_128_HMAC_SHA1_80"}), refused("SDES [no-AES_CM_128_HMAC_SHA1_80] not allowed")},
		{"flags SDES-off", withKey(offer, "flags", []any{"recrypt", "SDES-off"}), refused("flags [recrypt SDES-off] not allowed")},
		{"flags SDES-only NULL", withKey(offer, "flags", []any{"SDES-only-NULL_HMAC_SHA1_80"}), refused("flags [SDES-only-NULL_HMAC_SHA1_80] not allowed")},
		{"flags passthrough", withKey(offer, "flags", []any{"passthrough"}), refused("flags [passthrough] not allowed")},
		{"flags no port latching", withKey(offer, "flags", []any{"no-port-latching"}), refused("flags [no-port-latching] not allowed")},
		{"flags OSRTP", withKey(offer, "flags", []any{"OSRTP-offer"}), refused("flags [OSRTP-offer] not allowed")},
		{"flags a string", withKey(offer, "flags", "SDES-off"), refused("flags SDES-off not allowed")},
		{"flags a joined string", withKey(offer, "flags", "recrypt,SDES-unauthenticated_srtp"), refused("flags recrypt,SDES-unauthenticated_srtp not allowed")},
		{"track-state in an answer", withKey(withKey(offer, "command", "answer"), "flags", []any{"track-state"}), refused("flags [track-state] not allowed")},
		{"track-state in a query", withKey(withKey(offer, "command", "query"), "flags", []any{"track-state"}), refused("flags [track-state] not allowed")},
		{"track-state in a delete", withKey(withKey(offer, "command", "delete"), "flags", []any{"track-state"}), refused("flags [track-state] not allowed")},
		{"via-branch not tm's", withKey(offer, "via-branch", "z9hG4bK-branch"), refused(`via-branch "z9hG4bK-branch" not allowed`)},
		{"via-branch upper case", withKey(offer, "via-branch", strings.ToUpper(testBranch)), refused(`via-branch "Z9HG4BKB5A.0E8C11E1E2A8D8A3B7B0E3C1F9D7A1C2.1" not allowed`)},
		{"via-branch newline", withKey(offer, "via-branch", testBranch+"\n"), refused(`via-branch "` + testBranch + `\n" not allowed`)},
		{"via-branch prefix", withKey(offer, "via-branch", "x"+testBranch), refused(`via-branch "x` + testBranch + `" not allowed`)},
		{"via-branch 5-digit hash", withKey(offer, "via-branch", "z9hG4bKb5a01.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.1"), refused(`via-branch "z9hG4bKb5a01.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.1" not allowed`)},
		{"via-branch 3-digit index", withKey(offer, "via-branch", testBranch+"00"), refused(`via-branch "` + testBranch + `00" not allowed`)},
		{"via-branch short md5", withKey(offer, "via-branch", "z9hG4bKb5a.e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.1"), refused(`via-branch "z9hG4bKb5a.e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.1" not allowed`)},
		{"via-branch a list", withKey(offer, "via-branch", []any{testBranch}), refused(`via-branch ["` + testBranch + `"] not allowed`)},
		{"SDES a string", withKey(offer, "SDES", sdesOnly), refused("SDES only-AES_CM_128_HMAC_SHA1_80 not allowed")},
		{"SDES nested", withKey(offer, "SDES", []any{[]any{sdesOnly}}), refused("SDES [[only-AES_CM_128_HMAC_SHA1_80]] not allowed")},
		{"repeated", append(slices.Clone(offer), entry{"dra-request-id", "r2"}), refused(`key "dra-request-id" repeated`)},
		{"not a dictionary", []any{"offer"}, refused("request is not a dictionary")},
		{"unknown version", withKey(offer, "dra-proto", "3"), refused("dra-proto 3 not supported")},
		{"no version", withKey(offer, "dra-proto", nil), refused("dra-proto <nil> not supported")},
		{"other claim", withKey(offer, "dra-claim-uid", "x"), theirs("x", testEpoch)},
		{"no claim", withKey(offer, "dra-claim-uid", nil), theirs("<nil>", testEpoch)},
		{"old epoch", withKey(offer, "dra-relay-epoch", "0f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"), theirs(claimUID, "0f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e")},
		{"no epoch", withKey(offer, "dra-relay-epoch", nil), theirs(claimUID, "<nil>")},
		{"epoch an integer", withKey(offer, "dra-relay-epoch", int64(7)), theirs(claimUID, "7")},
		{"no request ID", withKey(offer, "dra-request-id", nil), refused("no dra-request-id")},
		{"empty request ID", withKey(offer, "dra-request-id", ""), refused("no dra-request-id")},
		{"no call-id", withKey(offer, "call-id", nil), refused("no call-id")},
		{"no from-tag", withKey(offer, "from-tag", nil), refused("no from-tag")},
		{"rollback", withKey(offer, "command", "rollback"), refused(`command "rollback" not allowed`)},
		{"dra-op on an offer", withKey(offer, "dra-op", "rollback"), refused("dra-op rollback on offer not allowed")},
		{"other dra-op", withKey(rollback, "dra-op", "delete"), refused("dra-op delete on query not allowed")},
		{"rollback, no prefix", withKey(rollback, "call-id", "c1"), refused(`rollback of call-id "c1" without the prefix "dra-rollback:"`)},
		{"rollback, no to-tag", withKey(rollback, "to-tag", nil), refused("rollback without to-tag")},
		// After the gate restarts, Kamailio's rollback still names the old epoch.
		{"rollback, old epoch", withKey(rollback, "dra-relay-epoch", "0f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"), theirs(claimUID, "0f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e")},
	} {
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	// Over 1024 bytes from Kamailio, but not once the dra-* keys are gone.
	big := withKey(withKey(offer, "sdp", strings.Repeat("x", 900)), "dra-request-id", "r3")
	if n := len(encodeNG("k2", big)); n <= maxRequest || n > maxIngress {
		t.Fatalf("big offer of %d bytes", n)
	}
	// None of those reached the backend. Requests that pass go there under
	// the gate's cookies and without their dra-* keys.
	del := withKey(withKey(offer, "command", "delete"), "dra-request-id", "r2")
	// A call of g2.cfg with WITH_SRTP, and SDES options that keep it strong.
	srtp := withKey(withKey(withKey(offer, "call-id", "c2"), "dra-request-id", "r4"), "SDES", []any{sdesOnly, "no-NULL_HMAC_SHA1_80"})
	srtp = withKey(srtp, "flags", []any{"recrypt"})
	// A branch offer of a call g2.cfg forks with WITH_FORK.
	fork := withKey(withKey(withKey(offer, "call-id", "c3"), "dra-request-id", "r5"), "via-branch", testBranch)
	// A re-INVITE's offer of g2.cfg with WITH_ROLLBACK.
	checkpoint := withKey(withKey(withKey(offer, "call-id", "c4"), "dra-request-id", "r6"), "flags", []any{"track-state"})
	// An offer of g2.cfg, which sets strict-source in offers and answers.
	strict := withKey(withKey(withKey(offer, "call-id", "c5"), "dra-request-id", "r7"), "flags", []any{"strict-source"})
	// A call of g2.cfg with WITH_DTLS.
	dtls := withKey(withKey(withKey(offer, "call-id", "c6"), "dra-request-id", "r8"), "SDES", []any{"off"})
	// An offer of g2.cfg with WITH_PORT_LATCHING.
	latch := withKey(withKey(withKey(offer, "call-id", "c7"), "dra-request-id", "r9"), "flags", []any{"strict-source", "port-latching"})
	for i, req := range []dict{offer, big, del, srtp, fork, checkpoint, strict, dtls, latch} {
		if reply := ask(t, k, g, string(encodeNG("k2", req))); reply != "k2 d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne" {
			t.Errorf("%s: reply %q", req[0].val, reply)
		}
		ng := slices.DeleteFunc(slices.Clone(req), func(e entry) bool { return strings.HasPrefix(e.key, "dra-") })
		if sent, want := receive(t, got), string(encodeNG(testEpoch+"-"+strconv.Itoa(i+1), ng)); sent != want {
			t.Errorf("%s: backend got %q, want %q", req[0].val, sent, want)
		}
	}
}

// A request ID goes to RTPengine once; the gate answers it again from its
// result, and refuses it with other content.
func TestEpochGateRequestIDs(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	const ok = " d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	del := dict{{"command", "delete"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"sip-message-type", "sip_request"},
		{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r2"}}
	reordered := slices.Concat(testOffer[1:4], testOffer[:1], testOffer[4:])
	for _, c := range []struct {
		name string
		req  dict
		want string
	}{
		{"offer", testOffer, "k1" + ok},
		{"offer again", testOffer, "k2" + ok},
		{"offer, keys reordered", reordered, "k3" + ok},
		{"offer, other SDP", withKey(testOffer, "sdp", "v=1\r\n"), refusal("k4", `request ID "r1" reused with other content`)},
		{"delete", del, "k5" + ok},
		{"delete from a reply", withKey(del, "sip-message-type", "sip_reply"), "k6 d6:result2:oke"},
		{"delete, other from-tag", withKey(del, "from-tag", "f2"), refusal("k7", `request ID "r2" reused with other content`)},
	} {
		if reply := ask(t, k, g, string(encodeNG(c.want[:2], c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	// RTPengine got the offer and the delete, once each.
	for _, want := range []string{"offer", "delete"} {
		if sent := receive(t, got); !strings.Contains(sent, "7:command"+strconv.Itoa(len(want))+":"+want) {
			t.Errorf("backend got %q, want the %s", sent, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

// logLines is a log that puts each line it is written on itself.
type logLines chan string

func (l logLines) Write(p []byte) (int, error) {
	l <- string(p)
	return len(p), nil
}

// A rollback query goes to RTPengine as a rollback of its call, journaled
// and sent once. Kamailio hears ok only when a checkpoint was restored.
func TestEpochGateRollback(t *testing.T) {
	const unrecognized = "d12:error-reason20:Unrecognized command6:result5:errore"
	nothing := refusal("k1", "nothing rolled back")
	for _, c := range []struct {
		name, reply, want, log string
	}{
		{"restored", "d11:rolled-backi1e6:result2:oke", "k1 d6:result2:oke", "rolled-back=1"},
		{"none outstanding", "d11:rolled-backi0e6:result2:oke", nothing, "rolled-back=0"},
		{"no rolled-back", "d6:result2:oke", nothing, "rolled-back=<nil>"},
		{"RTPengine 26.0", unrecognized, "k1 " + unrecognized, "rolled-back=<nil>"},
	} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		got := commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "rollback": c.reply})
		eg := testEpochGate(t, gateSide)
		path := filepath.Join(t.TempDir(), "journal")
		j, err := journal.Create(path, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = j.Close() })
		eg.journal = j
		log := make(logLines, 8)
		eg.backend.log = slog.New(slog.NewTextHandler(log, nil))
		go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

		ask(t, k, g, string(encodeNG("k1", testOffer)))
		receive(t, got)
		for range 2 {
			if reply := ask(t, k, g, string(encodeNG("k1", testRollback))); reply != c.want {
				t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
			}
		}
		want := dict{{"command", "rollback"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"to-tag", "t1"}}
		if sent := receive(t, got); !reflect.DeepEqual(sent, want) || len(got) != 0 {
			t.Errorf("%s: RTPengine got %v and %d more, want %v once", c.name, sent, len(got), want)
		}
		if l := receive(t, log); !strings.Contains(l, `msg="NG rollback" request=r2 `+c.log+" ") {
			t.Errorf("%s: log %q, want the rollback's with %s", c.name, l, c.log)
		}
		rs, err := journal.Records(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(rs) != 4 || rs[2].Kind != journal.Request || rs[2].ID != "r2" || rs[3].Kind != journal.Reply || rs[3].Digest != sha256.Sum256([]byte(c.reply)) {
			t.Errorf("%s: journal holds %+v, want the rollback's request and RTPengine's reply", c.name, rs)
		}
	}
}

// Kamailio takes any error to a rollback for a refusal and restores the
// call, so a rollback past its deadline gets no reply; asked again, it gets
// RTPengine's once the gate has it.
func TestEpochGateRollbackPastDeadline(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	release := make(chan struct{})
	holdBackend(t, backend, testEpoch+"-2", release)
	eg := testEpochGate(t, gateSide)
	// The offer is served under testEpochGate's minute deadline: a first
	// offer past its deadline would have the gate delete the call.
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	if reply := ask(t, k, g, string(encodeNG("k1", testOffer))); reply != "k1 d6:result4:ponge" {
		t.Fatalf("offer: reply %q", reply)
	}
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline, eg.drain = udp(t), testDeadline, time.Minute
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	t.Cleanup(func() {
		_ = g.Close()
		_ = gateSide.Close()
		_ = receive(t, done)
	})
	rollback := string(encodeNG("k2", testRollback))
	try := func() string {
		t.Helper()
		if _, err := k.WriteTo([]byte(rollback), g.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if err := k.SetReadDeadline(time.Now().Add(4 * testDeadline)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 2048)
		n, _ := k.Read(buf)
		return string(buf[:n])
	}
	if reply := try(); reply != "" {
		t.Errorf("rollback held past its deadline: reply %q, want none", reply)
	}
	close(release)
	reply := ""
	for i := 0; i < 25 && reply == ""; i++ {
		reply = try()
	}
	if reply != "k2 d6:result4:ponge" {
		t.Errorf("rollback asked again: reply %q, want RTPengine's", reply)
	}
}

// testDeadline passes while a fake RTPengine holds a reply, and is long
// enough for the gate to take a request it has just read.
const testDeadline = 200 * time.Millisecond

// holdBackend is RTPengine's end of the TCP NG connection: it puts each
// request on the channel it returns and answers it, the one under cookie
// held only once release is closed.
func holdBackend(t *testing.T, backend net.Conn, cookie string, release <-chan struct{}) <-chan string {
	t.Helper()
	t.Cleanup(func() { _ = backend.Close() })
	got := make(chan string, 4)
	go func() {
		r := bufio.NewReader(backend)
		for {
			c, v, err := readNG(r)
			if err != nil {
				return
			}
			got <- string(encodeNG(c, v))
			if c == cookie {
				<-release
			}
			if _, err := io.WriteString(backend, c+" d6:result4:ponge"); err != nil {
				return
			}
		}
	}()
	return got
}

// Past the deadline Kamailio hears that the outcome is unknown. After a
// reply within the drain the gate deletes the call that the first offer may
// have left and goes on, and a copy of the offer hears the same as the first.
func TestEpochGateLateReply(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	release := make(chan struct{})
	got := holdBackend(t, backend, testEpoch+"-1", release)
	eg := testEpochGate(t, gateSide)
	eg.deadline, eg.drain = testDeadline, time.Minute
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	if reply, want := ask(t, k, g, string(encodeNG("k1", testOffer))), refusal("k1", "no NG reply within "+testDeadline.String()+", outcome unknown"); reply != want {
		t.Errorf("reply %q, want %q", reply, want)
	}
	if sent, want := receive(t, got), testEpoch+"-1 "; !strings.HasPrefix(sent, want) {
		t.Errorf("backend got %q, want cookie %q", sent, want)
	}
	close(release)
	// The next requests must not miss their replies on a slow machine: a
	// new loop with a long deadline serves them once the first one ends.
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline = udp(t), time.Minute
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	for _, c := range []struct {
		want string
		req  dict
	}{
		{refusal("k2", "no NG reply within "+testDeadline.String()+", outcome unknown"), testOffer},
		{"k3 d6:result4:ponge", withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")},
	} {
		if reply := ask(t, k, g, string(encodeNG(c.want[:2], c.req))); reply != c.want {
			t.Errorf("reply %q, want %q", reply, c.want)
		}
	}
	// Only the gate's delete and r2 went to RTPengine after the late reply.
	for _, want := range []string{testEpoch + "-2 d7:command6:delete7:call-id2:c1", testEpoch + "-3 d7:command5:offer7:call-id2:c2"} {
		if sent := receive(t, got); !strings.HasPrefix(sent, want) {
			t.Errorf("backend got %q, want %q", sent, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

// The call of a re-INVITE goes on when the reply to its offer is late, so a
// copy of the offer gets RTPengine's reply.
func TestEpochGateLateReinvite(t *testing.T) {
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	eg := testEpochGate(t, gateSide)
	var replies []any
	send := func(v any) { replies = append(replies, v) }
	reinvite := withKey(testOffer, "dra-request-id", "r2")
	late := newRequest("k2", reinvite, send, time.Hour)
	go func() {
		r := bufio.NewReader(backend)
		for i := range 2 {
			cookie, _, err := readNG(r)
			if err != nil {
				return
			}
			// The re-INVITE's deadline passes before its reply.
			if i == 1 {
				late.timer.Stop()
				late.expire(time.Second)
			}
			_, _ = io.WriteString(backend, cookie+" d6:result2:oke")
		}
	}()
	for _, req := range []*ngRequest{newRequest("k1", testOffer, func(any) {}, 0), late, newRequest("k3", reinvite, send, 0)} {
		if err := eg.handle(req); err != nil {
			t.Fatalf("%s: %v", req.cookie, err)
		}
	}
	if want := []any{unknownReply(time.Second), dict{{"result", "ok"}}}; !reflect.DeepEqual(replies, want) || eg.sent != 2 {
		t.Errorf("replies %v after %d requests, want %v after 2", replies, eg.sent, want)
	}
}

// When RTPengine closes the connection with a request in flight, the gate
// ends. Kamailio hears once that the outcome is unknown, unless the
// request is a rollback, and the journal keeps it unknown.
func TestEpochGateBackendCloses(t *testing.T) {
	unknown := []journal.Kind{journal.Request, journal.Unknown, journal.TombstoneSet}
	for _, c := range []struct {
		name  string
		reqs  []dict   // RTPengine closes after reading the last
		late  bool     // and only once Kamailio has the timer's reply
		want  []string // Kamailio's replies to the last
		kinds []journal.Kind
	}{
		{"offer", []dict{testOffer}, false, []string{refusal("k1", "NG backend: EOF, outcome unknown")}, unknown},
		{"offer, closed after the deadline", []dict{testOffer}, true,
			[]string{refusal("k1", "no NG reply within "+testDeadline.String()+", outcome unknown")}, unknown},
		{"rollback", []dict{testOffer, testRollback}, false, nil,
			[]journal.Kind{journal.Request, journal.Reply, journal.Request, journal.Unknown}},
	} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		last := len(c.reqs) - 1
		release := make(chan struct{})
		go func() {
			r := bufio.NewReader(backend)
			for range last {
				cookie, _, err := readNG(r)
				if err != nil {
					return
				}
				if _, err := io.WriteString(backend, cookie+" d6:result2:oke"); err != nil {
					return
				}
			}
			_, _, _ = readNG(r)
			<-release
			_ = backend.Close()
		}()
		eg := testEpochGate(t, gateSide)
		if c.late {
			eg.deadline, eg.drain = testDeadline, time.Minute
		}
		path := filepath.Join(t.TempDir(), "journal")
		j, err := journal.Create(path, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = j.Close() })
		eg.journal = j
		done := make(chan error, 1)
		go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

		for _, req := range c.reqs[:last] {
			ask(t, k, g, string(encodeNG("k1", req)))
		}
		if _, err := k.WriteTo(encodeNG("k1", c.reqs[last]), g.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		var replies []string
		buf := make([]byte, 2048)
		read := func(wait time.Duration) bool {
			if err := k.SetReadDeadline(time.Now().Add(wait)); err != nil {
				t.Fatal(err)
			}
			n, err := k.Read(buf)
			if err == nil {
				replies = append(replies, string(buf[:n]))
			}
			return err == nil
		}
		if c.late {
			read(5 * time.Second)
		}
		close(release)
		if err := receive(t, done); !errors.Is(err, io.EOF) {
			t.Errorf("%s: serveNG ended with %v, want %v", c.name, err, io.EOF)
		}
		for read(4 * testDeadline) {
		}
		if !slices.Equal(replies, c.want) {
			t.Errorf("%s: replies %q, want %q", c.name, replies, c.want)
		}
		rs, err := journal.Records(path)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []journal.Kind
		for _, r := range rs {
			kinds = append(kinds, r.Kind)
		}
		if !slices.Equal(kinds, c.kinds) {
			t.Errorf("%s: journal holds kinds %v, want %v", c.name, kinds, c.kinds)
		}
	}
}

// failingJournal fails its Append number failAppend, from 1, and with
// failSync each Sync.
type failingJournal struct {
	*journal.Journal
	failAppend int
	failSync   bool
}

func (j *failingJournal) Append(r journal.Record) error {
	if j.failAppend--; j.failAppend == 0 {
		return syscall.ENOSPC
	}
	return j.Journal.Append(r)
}

func (j *failingJournal) Sync() error {
	if j.failSync {
		return syscall.EIO
	}
	return j.Journal.Sync()
}

// A request too long for RTPengine reaches neither it nor the journal, so
// its error is alone: joined with a failed sync's it would hide that one.
func TestEpochGateOverRequest(t *testing.T) {
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, nil)
	eg := testEpochGate(t, gateSide)
	eg.journal = &failingJournal{Journal: eg.journal.(*journal.Journal), failSync: true}
	long := withKey(testOffer, "sdp", strings.Repeat("x", maxRequest))
	err := eg.handle(&ngRequest{v: long, send: func(any) {}})
	if !errors.Is(err, errOverRequest) || errors.Is(err, syscall.EIO) {
		t.Errorf("handle() = %v, want %v alone", err, errOverRequest)
	}
	if s := eg.journal.Stats(); len(got) != 0 || s.Writes != 0 {
		t.Errorf("backend got %d requests and the journal %d writes, want none", len(got), s.Writes)
	}
}

// Kamailio gets an error at once for the offer that ends the gate, also
// when the failure is not in the exchange with RTPengine.
func TestEpochGateAnswersAtEnd(t *testing.T) {
	for _, c := range []struct {
		name       string
		failAppend int
		failSync   bool
		closed     bool // the connection to RTPengine
		want       error
	}{
		{name: "request not written", failAppend: 1, want: syscall.ENOSPC},
		{name: "request not synced", failSync: true, want: syscall.EIO},
		{name: "no deadline set", closed: true, want: io.ErrClosedPipe},
		{name: "reply not written", failAppend: 2, want: syscall.ENOSPC},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, k := udp(t), udp(t)
			gateSide, backend := net.Pipe()
			pipeBackend(t, backend, make(chan string, 1))
			if c.closed {
				_ = gateSide.Close()
			}
			eg := testEpochGate(t, gateSide)
			eg.journal = &failingJournal{eg.journal.(*journal.Journal), c.failAppend, c.failSync}
			done := make(chan error, 1)
			go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
			reply, want := ask(t, k, g, string(encodeNG("k1", testOffer))), "NG backend: "+c.want.Error()
			if !strings.HasPrefix(reply, "k1 ") || !strings.Contains(reply, want) || !strings.Contains(reply, "outcome unknown") {
				t.Errorf("reply %q, want an error with %q and an unknown outcome", reply, want)
			}
			if err := receive(t, done); !errors.Is(err, c.want) {
				t.Errorf("gate ended with %v, want %v", err, c.want)
			}
		})
	}
}

// Each record of a call that cannot be written ends the gate.
func TestEpochGateRecordFails(t *testing.T) {
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	query := withKey(withKey(testOffer, "command", "query"), "dra-request-id", "r3")
	const ok, warned = "d6:result2:oke", "d6:result2:ok7:warning12:no such calle"
	for _, c := range []struct {
		name       string
		offer, del string // RTPengine's replies
		reqs       []dict
		late       bool // the timer took the delete at its deadline
		drain      bool
		records    int
	}{
		{"own delete accepted", overReply, ok, []dict{testOffer, query}, false, false, 7},
		{"own delete with a warning", overReply, warned, []dict{testOffer, query}, false, false, 8},
		{"delete not sent in time", ok, ok, []dict{testOffer, del}, true, false, 7},
		{"call dropped", ok, ok, []dict{testOffer}, false, true, 3},
	} {
		for n := 1; n <= c.records+1; n++ {
			gateSide, backend := net.Pipe()
			commandBackend(t, backend, map[string]string{"offer": c.offer, "delete": c.del, "query": unknownCall, "list": emptyList})
			eg := testEpochGate(t, gateSide)
			j := &failingJournal{Journal: eg.journal.(*journal.Journal), failAppend: n}
			eg.journal = j
			var err error
			for _, d := range c.reqs {
				req := &ngRequest{v: d, send: func(any) {}}
				if c.late && value(d, "command") == "delete" {
					req.take()
				}
				if err = eg.handle(req); err != nil {
					break
				}
			}
			if c.drain && err == nil {
				eg.closeAdmission()
				_, _, _, err = eg.drained(129)
			}
			if fails := n <= c.records; errors.Is(err, syscall.ENOSPC) != fails || (j.failAppend <= 0) != fails {
				t.Errorf("%s: record %d of %d not written: error %v", c.name, n, c.records, err)
			}
		}
	}
}

// When RTPengine exits and another process listens on its port, the gate
// does not connect again: the first offer after the exit fails on the old
// connection, and the new listener gets no connection.
func TestEpochGateBackendReplaced(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gateSide, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gateSide.Close() })
	backend, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		if cookie, _, err := readNG(bufio.NewReader(backend)); err == nil {
			_, _ = io.WriteString(backend, cookie+" d6:result2:oke")
		}
		_ = backend.Close()
		_ = ln.Close()
	}()
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	eg.journal = j
	g, k := udp(t), udp(t)
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	if reply := ask(t, k, g, string(encodeNG("k1", testOffer))); reply != "k1 d6:result2:oke" {
		t.Fatalf("c1's offer: reply %q", reply)
	}
	receive(t, exited)
	// Go sets SO_REUSEADDR on a listener, so it binds while the old
	// connection's end is in FIN-WAIT-2.
	squatter, err := net.Listen("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan error, 1)
	go func() {
		c, err := squatter.Accept()
		if err == nil {
			_ = c.Close()
		}
		accepted <- err
	}()

	second := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")
	// The old connection had RTPengine's FIN before the write.
	if reply, want := ask(t, k, g, string(encodeNG("k2", second))), refusal("k2", "NG backend: EOF, outcome unknown"); reply != want {
		t.Errorf("c2's offer: reply %q, want %q", reply, want)
	}
	if err := receive(t, done); err == nil {
		t.Error("serveNG went on after the backend exited")
	}
	_ = squatter.Close()
	if err := receive(t, accepted); err == nil {
		t.Error("the listener on RTPengine's port got a connection")
	}
	rs, err := journal.Records(path)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []journal.Kind
	for _, r := range rs {
		kinds = append(kinds, r.Kind)
	}
	if want := []journal.Kind{journal.Request, journal.Reply, journal.Request, journal.Unknown, journal.TombstoneSet}; !slices.Equal(kinds, want) {
		t.Errorf("journal kinds %v, want %v", kinds, want)
	}
}

// A request still queued at its deadline, counted from when the gate read
// it, gets an error then and is never sent; the gate goes on.
func TestEpochGateQueueDeadline(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	release := make(chan struct{})
	got := holdBackend(t, backend, testEpoch+"-2", release)
	eg := testEpochGate(t, gateSide)
	// The offer gets its reply within the default long deadline.
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	ask(t, k, g, string(encodeNG("k1", testOffer)))
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline, eg.drain = udp(t), testDeadline, time.Minute
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	// RTPengine holds the answer's reply, so the next request waits.
	answer := withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r2")
	if reply, want := ask(t, k, g, string(encodeNG("k2", answer))), refusal("k2", "no NG reply within "+testDeadline.String()+", outcome unknown"); reply != want {
		t.Errorf("answer: reply %q, want %q", reply, want)
	}
	queued := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r3")
	if reply, want := ask(t, k, g, string(encodeNG("k3", queued))), refusal("k3", "NG request not sent within "+testDeadline.String()); reply != want {
		t.Errorf("queued offer: reply %q, want %q", reply, want)
	}
	close(release)
	// A ping answered shows that the queued offer was handled before it. A
	// ping needs no backend, so it can only expire in the queue; another
	// is asked until one is answered.
	for i := 0; ; i++ {
		cookie := "p" + strconv.Itoa(i)
		reply := ask(t, k, g, cookie+" d7:command4:pinge")
		if reply == cookie+" d6:result4:ponge" {
			break
		}
		if want := refusal(cookie, "NG request not sent within "+testDeadline.String()); reply != want {
			t.Fatalf("ping %d after the release: reply %q, want %q or %q", i, reply, cookie+" d6:result4:ponge", want)
		}
		if i == 25 {
			t.Fatalf("ping after the release: not answered in %d tries", i+1)
		}
	}
	// The gate goes on under testEpochGate's minute deadline, which a
	// loaded host does not miss.
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("second loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline = udp(t), time.Minute
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	offer := withKey(withKey(testOffer, "call-id", "c3"), "dra-request-id", "r4")
	if reply := ask(t, k, g, string(encodeNG("k4", offer))); reply != "k4 d6:result4:ponge" {
		t.Errorf("offer after the release: reply %q", reply)
	}
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Errorf("third loop ended with %v, want %v", err, net.ErrClosed)
	}
	for _, want := range []string{"2:c1", "2:c1", "2:c3"} {
		if sent := receive(t, got); !strings.Contains(sent, "7:call-id"+want) {
			t.Errorf("backend got %q, want call-id %s", sent, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

// A delete still queued at its deadline is journaled as not sent, and the
// gate sends it itself under a tombstone; Kamailio's delete sent again gets
// its result.
func TestEpochGateNotSent(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	release := make(chan struct{})
	got := holdBackend(t, backend, testEpoch+"-2", release)
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	eg.journal = j
	// The offer gets its reply within the default long deadline.
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	ask(t, k, g, string(encodeNG("k1", testOffer)))
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline, eg.drain = udp(t), testDeadline, time.Minute
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	// RTPengine holds the answer's reply, so the delete waits.
	ask(t, k, g, string(encodeNG("k2", withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r2"))))
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r3")
	if reply, want := ask(t, k, g, string(encodeNG("k3", del))), refusal("k3", "NG request not sent within "+testDeadline.String()); reply != want {
		t.Errorf("delete: reply %q, want %q", reply, want)
	}
	close(release)
	for _, want := range []string{"5:offer", "6:answer", "6:delete"} {
		if sent := receive(t, got); !strings.Contains(sent, "7:command"+want) {
			t.Errorf("backend got %q, want the %s", sent, want)
		}
	}
	// The delete sent again is served under the minute deadline, which a
	// loaded host does not miss.
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("second loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline = udp(t), time.Minute
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	if reply, want := ask(t, k, g, string(encodeNG("k4", del))), "k4 d6:result4:ponge"; reply != want {
		t.Errorf("delete sent again: reply %q, want %q", reply, want)
	}
	rs, err := journal.Records(path)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []journal.Kind
	for _, r := range rs {
		kinds = append(kinds, r.Kind)
	}
	want := []journal.Kind{journal.Request, journal.Reply, journal.Request, journal.Unknown, journal.Reply,
		journal.NotSent, journal.TombstoneSet, journal.Request, journal.Reply}
	if !slices.Equal(kinds, want) || rs[5].ID != "r3" || rs[7].ID != "r3" {
		t.Errorf("journal holds %+v, want kinds %v and the delete's request ID", rs, want)
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

// Without the whole reply within the drain, the stream's framing is unknown
// and the gate ends; it does not connect to RTPengine again.
func TestEpochGateDrainEnds(t *testing.T) {
	for _, sent := range []string{"", " d6:result"} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		go func() {
			cookie, _, err := readNG(bufio.NewReader(backend))
			if err == nil && sent != "" {
				_, _ = io.WriteString(backend, cookie+sent)
			}
		}()
		eg := testEpochGate(t, gateSide)
		eg.deadline, eg.drain = testDeadline, 50*time.Millisecond
		done := make(chan error, 1)
		go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
		if reply, want := ask(t, k, g, string(encodeNG("k1", testOffer))), refusal("k1", "no NG reply within "+testDeadline.String()+", outcome unknown"); reply != want {
			t.Errorf("%q: reply %q, want %q", sent, reply, want)
		}
		select {
		case err := <-done:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("%q: gate ended with %v", sent, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%q: gate went on", sent)
		}
		_ = backend.Close()
	}
}

// A slowJournal's sync of the request with ID id takes wait. It keeps the
// kinds of each ID's records.
type slowJournal struct {
	ngJournal
	id    string
	wait  time.Duration
	last  journal.Record
	kinds map[string][]journal.Kind
}

func (j *slowJournal) Append(r journal.Record) error {
	j.last = r
	j.kinds[r.ID] = append(j.kinds[r.ID], r.Kind)
	return j.ngJournal.Append(r)
}

func (j *slowJournal) Sync() error {
	if j.last.Kind == journal.Request && j.last.ID == j.id {
		time.Sleep(j.wait)
	}
	return j.ngJournal.Sync()
}

// slowGate runs a gate with the default bounds, whose sync of the request
// with ID id takes wait, for a test in a synctest bubble. ask gives it a
// request as readRequests does and returns the reply Kamailio gets within
// its 1000 ms, or nil; a reply past the deadline fails the test. RTPengine's
// requests are on got.
func slowGate(t *testing.T, id string, wait time.Duration) (ask func(dict) any, got <-chan dict, j *slowJournal) {
	t.Helper()
	gateSide, backend := net.Pipe()
	got = commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke",
		"delete": "d6:result2:oke", "rollback": "d11:rolled-backi1e6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	eg.deadline = ngDeadline
	j = &slowJournal{ngJournal: eg.journal, id: id, wait: wait, kinds: map[string][]journal.Kind{}}
	eg.journal = j
	reqs := make(chan *ngRequest, maxQueued)
	t.Cleanup(func() { close(reqs) })
	go func() {
		for req := range reqs {
			if err := eg.handle(req); err != nil {
				t.Errorf("the gate ended with %v", err)
				return
			}
		}
	}()
	return func(d dict) any {
		replies, read := make(chan any, 1), time.Now()
		reqs <- newRequest("", d, func(v any) {
			if took := time.Since(read); took > ngDeadline {
				t.Errorf("reply %v after %v", v, took)
			}
			replies <- v
		}, eg.deadline)
		select {
		case v := <-replies:
			return v
		case <-time.After(time.Second):
			return nil
		}
	}, got, j
}

// commands returns the commands and call-ids of the requests on got.
func commands(got <-chan dict) []string {
	var c []string
	for len(got) > 0 {
		d := <-got
		c = append(c, value(d, "command")+" "+value(d, "call-id"))
	}
	return c
}

var (
	ngOK        = dict{{"result", "ok"}}
	lateUnknown = errorReply(errors.New("no NG reply within 500ms, outcome unknown"))
)

// A sync that outlasts the deadline and the drain leaves the stream framed:
// Kamailio hears at the deadline that the outcome is unknown, and the gate
// sends the request after the sync and goes on with the other calls.
func TestEpochGateSlowSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ask, got, _ := slowGate(t, "r2", 2600*time.Millisecond)
		if r := ask(testOffer); !reflect.DeepEqual(r, ngOK) {
			t.Fatalf("c1's offer: reply %v", r)
		}
		start := time.Now()
		r := ask(withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2"))
		if took := time.Since(start); !reflect.DeepEqual(r, lateUnknown) || took != ngDeadline {
			t.Errorf("c2's offer: reply %v after %v, want %v after %v", r, took, lateUnknown, ngDeadline)
		}
		time.Sleep(3 * time.Second)
		answer := withKey(withKey(withKey(testOffer, "command", "answer"), "to-tag", "t1"), "dra-request-id", "r3")
		if r := ask(answer); !reflect.DeepEqual(r, ngOK) {
			t.Errorf("c1's answer: reply %v, want %v", r, ngOK)
		}
		// The gate deletes the call of a first offer with an unknown outcome.
		if c, want := commands(got), []string{"offer c1", "offer c2", "delete c2", "answer c1"}; !slices.Equal(c, want) {
			t.Errorf("RTPengine got %q, want %q", c, want)
		}
	})
}

// A request whose sync outlasts the deadline still goes to RTPengine, once,
// and before what Kamailio sends after the error or without a reply.
func TestEpochGateSlowSyncOrder(t *testing.T) {
	answer := withKey(withKey(withKey(testOffer, "command", "answer"), "to-tag", "t1"), "dra-request-id", "slow")
	reinvite := withKey(testOffer, "dra-request-id", "slow")
	rollback := withKey(testRollback, "dra-request-id", "slow")
	for _, c := range []struct {
		name       string
		slow, next dict
		reply      any // to slow
		want       []string
	}{
		{"answer, then the call's delete", answer, withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2"), lateUnknown,
			[]string{"offer c1", "answer c1", "delete c1"}},
		{"answer, then the same for a 2xx sent again", answer, answer, lateUnknown, []string{"offer c1", "answer c1"}},
		{"re-INVITE's offer, then a rollback", reinvite, testRollback, lateUnknown, []string{"offer c1", "offer c1", "rollback c1"}},
		{"rollback, then the same", rollback, rollback, nil, []string{"offer c1", "rollback c1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ask, got, _ := slowGate(t, "slow", 1500*time.Millisecond)
				ask(testOffer)
				if r := ask(c.slow); !reflect.DeepEqual(r, c.reply) {
					t.Errorf("reply %v, want %v", r, c.reply)
				}
				r := ask(c.next)
				for i := 0; i < 4 && !reflect.DeepEqual(r, ngOK); i++ {
					time.Sleep(time.Second)
					r = ask(c.next)
				}
				if !reflect.DeepEqual(r, ngOK) {
					t.Errorf("next request: reply %v, want %v", r, ngOK)
				}
				if c, want := commands(got), c.want; !slices.Equal(c, want) {
					t.Errorf("RTPengine got %q, want %q", c, want)
				}
			})
		})
	}
}

// A rollback that waits in the queue past its deadline still goes to
// RTPengine, once, in its turn.
func TestEpochGateQueuedRollback(t *testing.T) {
	reinvite := withKey(testOffer, "dra-request-id", "re")
	other := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "slow")
	for _, c := range []struct {
		name   string
		before []dict
		slow   dict
		want   []string
	}{
		{"behind its call's offer", nil, withKey(testOffer, "dra-request-id", "slow"),
			[]string{"offer c1", "offer c1", "rollback c1", "delete c1"}},
		{"behind another call's offer", []dict{reinvite}, other,
			[]string{"offer c1", "offer c1", "offer c2", "delete c2", "rollback c1", "delete c1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ask, got, j := slowGate(t, "slow", 5800*time.Millisecond)
				ask(testOffer)
				for _, d := range c.before {
					ask(d)
				}
				ask(c.slow)
				for range 5 {
					if r := ask(testRollback); r != nil {
						t.Errorf("rollback in the queue: reply %v, want none", r)
					}
				}
				ask(withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r3"))
				time.Sleep(time.Second)
				if r := ask(testRollback); !reflect.DeepEqual(r, ngOK) {
					t.Errorf("rollback asked again: reply %v, want %v", r, ngOK)
				}
				if k, want := j.kinds[value(testRollback, "dra-request-id")], []journal.Kind{journal.Request, journal.Unknown, journal.Reply}; !slices.Equal(k, want) {
					t.Errorf("the rollback's journal records are of kinds %v, want %v", k, want)
				}
				if c, want := commands(got), c.want; !slices.Equal(c, want) {
					t.Errorf("RTPengine got %q, want %q", c, want)
				}
			})
		})
	}
}

// A rollback that expired in the queue is not sent while the other side's
// offer waits for its answer, whichever side offered last. One in time is.
func TestEpochGateQueuedRollbackCrossing(t *testing.T) {
	mine := withKey(testOffer, "dra-request-id", "mine")
	theirs := withKey(withKey(testOffer, "from-tag", "t1"), "dra-request-id", "theirs")
	theirRollback := withKey(withKey(withKey(testRollback, "from-tag", "t1"), "to-tag", "f1"), "dra-request-id", "their-rollback")
	answer := withKey(withKey(testOffer, "command", "answer"), "to-tag", "t1")
	for _, c := range []struct {
		name   string
		before []dict
		want   []string // after the offers and answers of before
	}{
		{"theirs alone", []dict{theirs}, []string{"rollback c1"}},
		{"theirs last", []dict{mine, theirs}, []string{"rollback c1"}},
		{"mine last", []dict{theirs, mine}, []string{"rollback c1"}},
		{"theirs answered", []dict{theirs, withKey(answer, "dra-request-id", "a2"), mine}, []string{"rollback c1", "rollback c1"}},
		{"theirs refused its answer", []dict{theirs, withKey(withKey(answer, "dra-request-id", "a2"), "sdp", "refused"), mine}, []string{"rollback c1"}},
		{"theirs rolled back", []dict{theirs, theirRollback, mine}, []string{"rollback c1", "rollback c1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ask, got, _ := slowGate(t, "slow", 2*time.Second)
				for _, d := range append([]dict{testOffer, withKey(answer, "dra-request-id", "a1")}, c.before...) {
					if r := ask(d); !reflect.DeepEqual(r, ngOK) && value(d, "sdp") != "refused" {
						t.Fatalf("%s %s: reply %v", value(d, "command"), value(d, "dra-request-id"), r)
					}
				}
				commands(got)
				ask(withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "slow"))
				if r := ask(withKey(testRollback, "dra-request-id", "late")); r != nil {
					t.Errorf("rollback in the queue: reply %v, want none", r)
				}
				time.Sleep(time.Second)
				if r := ask(testRollback); !reflect.DeepEqual(r, ngOK) {
					t.Errorf("rollback in time: reply %v, want %v", r, ngOK)
				}
				if c, want := commands(got), append([]string{"offer c2", "delete c2"}, c.want...); !slices.Equal(c, want) {
					t.Errorf("RTPengine got %q, want %q", c, want)
				}
			})
		})
	}
}

// A gate that has not seen the call ends on an expired rollback and sends
// nothing.
func TestEpochGateQueuedRollbackUnknownCall(t *testing.T) {
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, nil)
	eg := testEpochGate(t, gateSide)
	req := newRequest("", testRollback, func(v any) { t.Errorf("reply %v, want none", v) }, 0)
	req.expire(ngDeadline)
	if err := eg.handle(req); err == nil || !strings.Contains(err.Error(), "the gate's state is lost") {
		t.Errorf("the gate went on with %v, want its state lost", err)
	}
	if c := commands(got); len(c) != 0 {
		t.Errorf("RTPengine got %q, want nothing", c)
	}
}

// When RTPengine does not read, the gate ends at the deadline and the drain
// from the send. Kamailio still hears that the outcome is unknown, here from
// the gate: a loaded host can run the request's timer that late.
func TestEpochGateBlockedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gateSide, backend := net.Pipe()
		t.Cleanup(func() { _ = backend.Close() })
		eg := testEpochGate(t, gateSide)
		eg.deadline = ngDeadline
		var sent []any
		start := time.Now()
		if err := eg.handle(&ngRequest{v: testOffer, send: func(v any) { sent = append(sent, v) }}); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("the gate went on with %v, want %v", err, os.ErrDeadlineExceeded)
		}
		if took := time.Since(start); took != ngDeadline+ngDrain {
			t.Errorf("the gate ended after %v, want %v", took, ngDeadline+ngDrain)
		}
		if want := []any{lateUnknown}; !reflect.DeepEqual(sent, want) {
			t.Errorf("Kamailio got %v, want %v", sent, want)
		}
	})
}

// On a loaded host a request's timer can have fired but not answered yet
// when the drain ends. The gate then answers as the timer would.
func TestEpochGateLateTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gateSide, backend := net.Pipe()
		t.Cleanup(func() { _ = backend.Close() })
		eg := testEpochGate(t, gateSide)
		eg.deadline = ngDeadline
		var sent []any
		fired := make(chan struct{})
		req := &ngRequest{v: testOffer, send: func(v any) { sent = append(sent, v) },
			timer: time.AfterFunc(0, func() { close(fired) })}
		<-fired
		if err := eg.handle(req); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("the gate went on with %v, want %v", err, os.ErrDeadlineExceeded)
		}
		if want := []any{lateUnknown}; !reflect.DeepEqual(sent, want) {
			t.Errorf("Kamailio got %v, want %v", sent, want)
		}
	})
}

// A request that may change RTPengine's state is in the journal before
// RTPengine gets it, and its reply after; a query is not in it.
func TestEpochGateJournal(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	eg.journal = j
	// For each request, whether the journal's last record was its Request.
	before := make(chan bool, 4)
	go func() {
		r := bufio.NewReader(backend)
		for {
			cookie, v, err := readNG(r)
			if err != nil {
				return
			}
			rs, err := journal.Records(path)
			before <- err == nil && len(rs) > 0 && rs[len(rs)-1].Kind == journal.Request &&
				rs[len(rs)-1].Digest == sha256.Sum256(encodeNG(cookie, v))
			if _, err := io.WriteString(backend, cookie+" d6:result2:oke"); err != nil {
				return
			}
		}
	}()
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	query := withKey(withKey(testOffer, "command", "query"), "dra-request-id", "r2")
	for _, c := range []struct {
		name          string
		req           dict
		want          string
		sent, journal bool // journal: its Request record came first
	}{
		{"offer", testOffer, "k1 d6:result2:oke", true, true},
		{"query", query, "k1 d6:result2:oke", true, false},
	} {
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
		if c.sent {
			if got := receive(t, before); got != c.journal {
				t.Errorf("%s: journaled before it was sent: %v, want %v", c.name, got, c.journal)
			}
		}
	}
	want := []journal.Record{
		{Seq: 1, Kind: journal.Request, ID: "r1", CallID: "c1", FromTag: "f1", Result: "offer", Digest: sha256.Sum256(encodeNG(testEpoch+"-1", testOffer[:4]))},
		{Seq: 2, Kind: journal.Reply, ID: "r1", CallID: "c1", FromTag: "f1", Result: "ok", Digest: sha256.Sum256([]byte("d6:result2:oke"))},
	}
	if rs, err := journal.Records(path); err != nil || !slices.Equal(rs, want) {
		t.Errorf("journal holds %+v, %v; want %+v", rs, err, want)
	}
	if len(before) != 0 {
		t.Error("RTPengine got more requests")
	}
}

// commandBackend is RTPengine's end of the TCP NG connection; it answers
// each request with replies[command], a bencoded dictionary, or with an
// error if its SDP is "refused". It returns the first 16 requests.
func commandBackend(t *testing.T, backend net.Conn, replies map[string]string) <-chan dict {
	t.Helper()
	t.Cleanup(func() { _ = backend.Close() })
	got := make(chan dict, 16)
	go func() {
		r := bufio.NewReader(backend)
		for {
			cookie, v, err := readNG(r)
			if err != nil {
				return
			}
			d, _ := v.(dict)
			select {
			case got <- d:
			default:
			}
			reply := replies[value(d, "command")]
			if value(d, "sdp") == "refused" {
				reply = "d6:result5:errore"
			}
			if _, err := io.WriteString(backend, cookie+" "+reply); err != nil {
				return
			}
		}
	}()
	return got
}

// RTPengine answers a delete for a call it does not have with ok and a
// warning, so the journal holds such a delete's outcome as unknown.
func TestEpochGateDeleteWarning(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "delete": "d6:result2:ok7:warning12:no such calle"})
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	for _, req := range []dict{testOffer, del} {
		if reply := ask(t, k, g, string(encodeNG("k1", req))); !strings.HasPrefix(reply, "k1 d6:result2:ok") {
			t.Fatalf("%s: reply %q", req[0].val, reply)
		}
	}
	rs, err := journal.Records(path)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []journal.Kind
	for _, r := range rs {
		kinds = append(kinds, r.Kind)
	}
	want := []journal.Kind{journal.Request, journal.Reply, journal.Request, journal.Unknown, journal.Reply}
	if !slices.Equal(kinds, want) || !rs[len(rs)-1].Warning || rs[1].Warning {
		t.Errorf("journal holds %+v, want kinds %v and a warning on the last only", rs, want)
	}
}

// A query that finds no call after its delete confirms the call gone,
// once; before the delete, that is not the delete's result.
func TestEpochGateGone(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "delete": "d6:result2:oke",
		"query": unknownCall})
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	query := withKey(testOffer, "command", "query")
	for i, req := range []dict{
		testOffer,
		withKey(query, "dra-request-id", "r2"),
		withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r3"),
		withKey(query, "dra-request-id", "r4"),
		withKey(query, "dra-request-id", "r5"),
	} {
		want := "k1 d6:result2:oke"
		if value(req, "command") == "query" {
			want = "k1 " + unknownCall
		}
		if reply := ask(t, k, g, string(encodeNG("k1", req))); reply != want {
			t.Fatalf("request %d: reply %q, want %q", i+1, reply, want)
		}
	}
	rs, err := journal.Records(path)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []journal.Kind
	for _, r := range rs {
		kinds = append(kinds, r.Kind)
	}
	want := []journal.Kind{journal.Request, journal.Reply, journal.Request, journal.Reply, journal.Gone}
	if !slices.Equal(kinds, want) || rs[4].ID != "r4" || rs[4].Result != "error" {
		t.Errorf("journal holds %+v, want kinds %v and r4's reply last", rs, want)
	}
}

// RTPengine answers a query for a call it does not have with result
// "error"; "Unknown call-id" under another result does not confirm a
// deleted call gone.
func TestEpochGateGoneNeedsError(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "delete": "d6:result2:oke",
		"query": "d6:result2:ok12:error-reason15:Unknown call-ide"})
	eg := testEpochGate(t, gateSide)
	j := &syncJournal{Journal: eg.journal.(*journal.Journal)}
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	for _, req := range []dict{
		testOffer,
		withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2"),
		withKey(withKey(testOffer, "command", "query"), "dra-request-id", "r3"),
	} {
		ask(t, k, g, string(encodeNG("k1", req)))
	}
	if a := j.appended.Load(); a != 4 {
		t.Errorf("%d records appended, want 4, with no Gone", a)
	}
}

// A first offer with an unknown outcome leaves a tombstone, and the gate
// sends RTPengine a delete of its own for the call. The tombstone stays
// until that delete is accepted or a query finds the call gone. Kamailio's
// delete gets the result of the gate's, and an answer is refused.
func TestEpochGateTombstone(t *testing.T) {
	offer := []journal.Kind{journal.Request, journal.Unknown, journal.TombstoneSet}
	for _, c := range []struct {
		name  string
		del   string // the delete's reply
		after []journal.Kind
	}{
		{"accepted", "d6:result2:oke", []journal.Kind{journal.Request, journal.Reply, journal.TombstoneClear, journal.Gone}},
		{"gone", "d6:result2:ok7:warning12:no such calle",
			[]journal.Kind{journal.Request, journal.Unknown, journal.Reply, journal.Gone, journal.TombstoneClear}},
	} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		commandBackend(t, backend, map[string]string{"offer": overReply, "delete": c.del,
			"query": "d6:result5:error12:error-reason15:Unknown call-ide"})
		eg := testEpochGate(t, gateSide)
		path := filepath.Join(t.TempDir(), "journal")
		j, err := journal.Create(path, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = j.Close() })
		eg.journal = j
		go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

		for _, r := range []struct {
			req  dict
			want string
		}{
			{testOffer, "k1 d6:result5:error"},
			{withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r2"), refusal("k1", "answer for a call-id already deleted")},
			{withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r3"), "k1 " + c.del},
			{withKey(withKey(testOffer, "command", "query"), "dra-request-id", "r4"), "k1 d6:result5:error"},
		} {
			if reply := ask(t, k, g, string(encodeNG("k1", r.req))); !strings.HasPrefix(reply, r.want) {
				t.Errorf("%s: %s: reply %q, want %q", c.name, r.req[0].val, reply, r.want)
			}
		}
		rs, err := journal.Records(path)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []journal.Kind
		for _, r := range rs {
			kinds = append(kinds, r.Kind)
		}
		if want := slices.Concat(offer, c.after); !slices.Equal(kinds, want) || rs[3].ID != "" {
			t.Errorf("%s: journal holds %+v, want kinds %v and the gate's delete without an ID", c.name, rs, want)
		}
	}
}

// Kamailio's delete waits behind a first offer whose outcome is unknown,
// past its deadline. RTPengine gets one delete, the gate's own, and
// Kamailio's delete sent again gets its result.
func TestEpochGateDeleteBehindUnknownOffer(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	release := make(chan struct{})
	got := holdBackend(t, backend, testEpoch+"-1", release)
	eg := testEpochGate(t, gateSide)
	eg.deadline, eg.drain = testDeadline, time.Minute
	done, handled := make(chan error, 1), make(chan struct{}, 2)
	go func() {
		done <- serveNG(g, eg.backend.log, eg.deadline, func(req *ngRequest) error {
			defer func() { handled <- struct{}{} }()
			return eg.handle(req)
		})
	}()
	if reply, want := ask(t, k, g, string(encodeNG("k1", testOffer))), refusal("k1", "no NG reply within "+testDeadline.String()+", outcome unknown"); reply != want {
		t.Errorf("offer: reply %q, want %q", reply, want)
	}
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	if reply, want := ask(t, k, g, string(encodeNG("k2", del))), refusal("k2", "NG request not sent within "+testDeadline.String()); reply != want {
		t.Errorf("delete: reply %q, want %q", reply, want)
	}
	close(release)
	for _, want := range []string{"5:offer", "6:delete"} {
		if sent := receive(t, got); !strings.Contains(sent, "7:command"+want) {
			t.Errorf("backend got %q, want the %s", sent, want)
		}
	}
	// A loop whose socket is closed can end with the delete still queued,
	// so wait until it has handled the offer and the delete.
	receive(t, handled)
	receive(t, handled)
	_ = g.Close()
	if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("first loop ended with %v, want %v", err, net.ErrClosed)
	}
	g, eg.deadline = udp(t), time.Minute
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	if reply, want := ask(t, k, g, string(encodeNG("k3", del))), "k3 d6:result4:ponge"; reply != want {
		t.Errorf("delete sent again: reply %q, want %q", reply, want)
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

// A re-INVITE's offer with an unknown outcome leaves no tombstone and gets
// no delete: its call is up, and its delete comes with the BYE.
func TestEpochGateReinviteUnknown(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	over := "d6:result2:ok3:sdp" + strconv.Itoa(maxReply) + ":" + strings.Repeat("x", maxReply) + "e"
	go func() {
		r := bufio.NewReader(backend)
		for _, body := range []string{"d6:result2:oke", over} {
			cookie, _, err := readNG(r)
			if err != nil {
				return
			}
			if _, err := io.WriteString(backend, cookie+" "+body); err != nil {
				return
			}
		}
	}()
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	ask(t, k, g, string(encodeNG("k1", testOffer)))
	ask(t, k, g, string(encodeNG("k2", withKey(testOffer, "dra-request-id", "r2"))))
	rs, err := journal.Records(path)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []journal.Kind
	for _, r := range rs {
		kinds = append(kinds, r.Kind)
	}
	if want := []journal.Kind{journal.Request, journal.Reply, journal.Request, journal.Unknown}; !slices.Equal(kinds, want) {
		t.Errorf("journal holds kinds %v, want %v", kinds, want)
	}
}

// syncJournal counts the records appended to a journal and those of them
// a Sync has put on disk. If appends is set, each Append puts on it how
// many records were on disk before it.
type syncJournal struct {
	*journal.Journal
	appended, synced atomic.Int64
	appends          chan int64
}

func (j *syncJournal) Append(r journal.Record) error {
	synced := j.synced.Load()
	j.appended.Add(1)
	err := j.Journal.Append(r)
	if j.appends != nil {
		j.appends <- synced
	}
	return err
}

func (j *syncJournal) Sync() error {
	n := j.appended.Load()
	err := j.Journal.Sync()
	j.synced.Store(n)
	return err
}

// A tombstone is on disk before the gate answers or writes anything else.
func TestEpochGateTombstoneSynced(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	over := "d6:result2:ok3:sdp" + strconv.Itoa(maxReply) + ":" + strings.Repeat("x", maxReply) + "e"
	commandBackend(t, backend, map[string]string{"offer": over, "delete": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	j := &syncJournal{Journal: eg.journal.(*journal.Journal), appends: make(chan int64, 8)}
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	if reply := ask(t, k, g, string(encodeNG("k1", testOffer))); !strings.HasPrefix(reply, "k1 d6:result5:error") {
		t.Fatalf("reply %q", reply)
	}
	// The offer's Request, Unknown and TombstoneSet, then the Request, Reply
	// and TombstoneClear of the gate's delete.
	var synced []int64
	for range 6 {
		synced = append(synced, receive(t, j.appends))
	}
	if want := []int64{0, 1, 1, 3, 4, 4}; !slices.Equal(synced, want) {
		t.Errorf("records on disk at each append: %v, want %v", synced, want)
	}
}

// When the gate ends, every record it wrote is on disk.
func TestEpochGateEndSynced(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	// No reply to the answer: the gate ends when the drain is over.
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	eg.deadline, eg.drain = testDeadline, 100*time.Millisecond
	j := &syncJournal{Journal: eg.journal.(*journal.Journal)}
	eg.journal = j
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	ask(t, k, g, string(encodeNG("k1", testOffer)))
	answer := withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r2")
	ask(t, k, g, string(encodeNG("k2", answer)))
	if err := receive(t, done); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("gate ended with %v", err)
	}
	if a, s := j.appended.Load(), j.synced.Load(); s != a {
		t.Errorf("%d records appended, %d synced", a, s)
	}
}

// A call is accepted only with journal room for every record it may need.
func TestEpochGateJournalFull(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	// Room for one call and the epoch's two records, not for a second call.
	j, err := journal.Create(filepath.Join(t.TempDir(), "journal"), (recordsPerCall+3)*journal.MaxRecord)
	if err != nil {
		t.Fatal(err)
	}
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	if reply := ask(t, k, g, string(encodeNG("k1", testOffer))); !strings.HasPrefix(reply, "k1 d6:result2:ok") {
		t.Errorf("first call: reply %q", reply)
	}
	second := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")
	if reply, want := ask(t, k, g, string(encodeNG("k2", second))), refusal("k2", "journal: full"); reply != want {
		t.Errorf("second call: reply %q, want %q", reply, want)
	}
	// The full journal closed admission and asks for a drain.
	select {
	case <-eg.full:
	default:
		t.Error("no drain for the full journal")
	}
	third := withKey(withKey(testOffer, "call-id", "c3"), "dra-request-id", "r3")
	if reply, want := ask(t, k, g, string(encodeNG("k3", third))), refusal("k3", "admission closed: the relay drains"); reply != want {
		t.Errorf("third call: reply %q, want %q", reply, want)
	}
	receive(t, got)
	if len(got) != 0 {
		t.Errorf("backend got %q", <-got)
	}
}

// docs/known-issues.md gives the journal room that an answered call takes,
// 1832 bytes, and each of its answered re-INVITEs, 864, or 5040 while the
// call is up. The Call-ID and tags have 32 characters, the request IDs the
// form of g2.cfg.
func TestEpochGateJournalPerCall(t *testing.T) {
	const size, calls = 1 << 20, 90
	for _, tc := range []struct {
		reinvites, perCall int
		up                 bool
	}{{0, 1832, false}, {1, 1832 + 864, false}, {0, 6368, true}, {1, 6368 + 5040, true}} {
		reinvites, perCall := tc.reinvites, tc.perCall
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		pipeBackend(t, backend, make(chan string, calls*(3+2*reinvites)))
		eg := testEpochGate(t, gateSide)
		j := eg.journal.(*journal.Journal)
		done := make(chan error, 1)
		go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
		from, to := strings.Repeat("f", 32), strings.Repeat("t", 32)
		sdp, toTag := dict{{"sdp", "v=0\r\n"}}, dict{{"to-tag", to}}
		for call := range calls {
			callID := fmt.Sprintf("%032d", call)
			send := func(cmd, id string, more ...entry) {
				req := slices.Concat(dict{{"command", cmd}, {"call-id", callID}, {"from-tag", from}}, more,
					dict{{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", callID + "-" + id}})
				if reply := ask(t, k, g, string(encodeNG("k1", req))); !strings.HasPrefix(reply, "k1 d6:result2:ok") {
					t.Fatalf("call %d: %s %s: reply %q", call, cmd, id, reply)
				}
			}
			send("offer", "10001-1-o", sdp...)
			send("answer", "10001-"+to+"-a", slices.Concat(sdp, toTag)...)
			for i := range reinvites {
				cseq := strconv.Itoa(10002 + i)
				send("offer", cseq+"-1-o", slices.Concat(sdp, toTag)...)
				send("answer", cseq+"-"+to+"-a", slices.Concat(sdp, toTag)...)
			}
			if !tc.up {
				send("delete", "10001-1-d")
			}
		}
		_ = g.Close()
		if err := receive(t, done); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("the gate ended with %v, want %v", err, net.ErrClosed)
		}
		left := 0
		for j.Reserve(1) == nil {
			left++
		}
		// 16 bytes of magic, and the epoch's two records.
		if want := (size-16-calls*perCall)/journal.MaxRecord - 2; left != want {
			t.Errorf("%d calls with %d re-INVITEs each, up %t, left room for %d records, want %d", calls, reinvites, tc.up, left, want)
		}
	}
}

// A call whose delete was accepted keeps room only for a record that it is
// gone; the rest goes to the next call.
func TestEpochGateDeleteGivesBackRoom(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 8)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	// Room for the epoch's records, a call and 4 records more.
	j, err := journal.Create(filepath.Join(t.TempDir(), "journal"), (2+recordsPerCall+4)*journal.MaxRecord)
	if err != nil {
		t.Fatal(err)
	}
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	answer := withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r2")
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r3")
	second := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r4")
	for _, req := range []dict{testOffer, answer, del, second} {
		if reply := ask(t, k, g, string(encodeNG("k1", req))); !strings.HasPrefix(reply, "k1 d6:result2:ok") {
			t.Errorf("%s %s: reply %q", value(req, "command"), value(req, "call-id"), reply)
		}
	}
}

// Once admission is closed, a new call is refused before the journal and
// RTPengine; the calls in progress go on, re-INVITEs included.
func TestEpochGateAdmissionClosed(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	ok := "d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	if reply := ask(t, k, g, string(encodeNG("k1", testOffer))); reply != "k1 "+ok {
		t.Fatalf("first call: reply %q", reply)
	}
	receive(t, got)
	if n, _ := eg.closeAdmission(); n != 1 {
		t.Errorf("closeAdmission() = %d, want the first cookie's 1", n)
	}
	second := withKey(withKey(testOffer, "call-id", "c2"), "dra-request-id", "r2")
	if reply, want := ask(t, k, g, string(encodeNG("k2", second))), refusal("k2", "admission closed: the relay drains"); reply != want {
		t.Errorf("new call: reply %q, want %q", reply, want)
	}
	reinvite := withKey(testOffer, "dra-request-id", "r3")
	if reply := ask(t, k, g, string(encodeNG("k3", reinvite))); reply != "k3 "+ok {
		t.Errorf("re-INVITE: reply %q", reply)
	}
	for _, want := range []string{"5:query", "5:offer"} {
		if sent := receive(t, got); !strings.Contains(sent, want) {
			t.Errorf("backend got %q, want the re-INVITE's %s", sent, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("backend also got %q", <-got)
	}
}

// Once admission is closed, RTPengine gets an offer of a known call only if
// a query finds the call, as it would make a new session otherwise. Answers
// and deletes need no query, nor does an offer while admission is open.
func TestEpochGateReofferAfterClose(t *testing.T) {
	over := "d6:result2:ok3:sdp" + strconv.Itoa(maxReply) + ":" + strings.Repeat("x", maxReply) + "e"
	answer := withKey(withKey(withKey(testOffer, "command", "answer"), "to-tag", "t1"), "dra-request-id", "r2")
	reoffer := withKey(testOffer, "dra-request-id", "r3")
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r4")
	refused := refusal("k1", "admission closed: RTPengine has no such call")
	for _, tc := range []struct {
		name, sdp, query string // the first offer's SDP, the query's reply
		open             bool
		want             string // the reply to reoffer
		sent             []string
	}{
		{"call up", "v=0\r\n", "d6:result2:oke", false, "k1 d6:result2:oke", []string{"offer", "answer", "query", "offer", "delete"}},
		{"long reply", "v=0\r\n", over, false, "k1 d6:result2:oke", []string{"offer", "answer", "query", "offer", "delete"}},
		{"query refused", "v=0\r\n", "d6:result5:error12:error-reason4:busye", false, "k1 d6:result2:oke", []string{"offer", "answer", "query", "offer", "delete"}},
		{"dropped by RTPengine", "v=0\r\n", unknownCall, false, refused, []string{"offer", "answer", "query", "delete"}},
		{"first offer refused", "refused", unknownCall, false, refused, []string{"offer", "answer", "query", "delete"}},
		{"admission open", "v=0\r\n", unknownCall, true, "k1 d6:result2:oke", []string{"offer", "answer", "offer", "delete"}},
	} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		got := commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke", "query": tc.query, "delete": "d6:result2:oke"})
		eg := testEpochGate(t, gateSide)
		go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
		ask(t, k, g, string(encodeNG("k1", withKey(testOffer, "sdp", tc.sdp))))
		if !tc.open {
			eg.closeAdmission()
		}
		ask(t, k, g, string(encodeNG("k1", answer)))
		if reply := ask(t, k, g, string(encodeNG("k1", reoffer))); reply != tc.want {
			t.Errorf("%s: reply %q, want %q", tc.name, reply, tc.want)
		}
		ask(t, k, g, string(encodeNG("k1", del)))
		var sent []string
		for len(got) > 0 {
			d := <-got
			sent = append(sent, value(d, "command"))
			if call := value(d, "call-id"); call != "c1" {
				t.Errorf("%s: %s of call %q, want c1", tc.name, value(d, "command"), call)
			}
		}
		if !slices.Equal(sent, tc.sent) {
			t.Errorf("%s: backend got %q, want %q", tc.name, sent, tc.sent)
		}
	}
}

// If the query before a later offer fails, the gate ends without the offer.
func TestEpochGateReofferQueryFails(t *testing.T) {
	gateSide, backend := net.Pipe()
	eg := testEpochGate(t, gateSide)
	eg.closed, eg.calls["c1"] = true, &callState{offered: true}
	go func() {
		_, _, _ = readNG(bufio.NewReader(backend))
		_ = backend.Close()
	}()
	err := eg.handle(&ngRequest{v: testOffer, send: func(any) {}})
	if !errors.Is(err, io.EOF) || !strings.HasPrefix(err.Error(), "query: ") || eg.sent != 1 {
		t.Errorf("handle() = %v after %d requests, want the query's EOF after 1", err, eg.sent)
	}
}

// Once admission is closed, an offer on a deleted via-branch is refused as before the close.
func TestEpochGateReofferDeletedBranch(t *testing.T) {
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke", "query": "d6:result2:oke", "delete": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	offers, answer, bdel := forkRequests()
	for _, req := range []dict{offers[0], offers[1], answer, bdel} {
		if err := eg.handle(&ngRequest{v: req, send: func(any) {}}); err != nil {
			t.Fatal(err)
		}
	}
	eg.closeAdmission()
	sent := eg.sent
	branch := value(bdel, "via-branch")
	again := withKey(withKey(offers[0], "via-branch", branch), "dra-request-id", "r9")
	var reply any
	if err := eg.handle(&ngRequest{v: again, send: func(v any) { reply = v }}); err != nil {
		t.Fatal(err)
	}
	d, _ := reply.(dict)
	if want := "offer for a via-branch already deleted"; value(d, "error-reason") != want || eg.sent != sent {
		t.Errorf("reply %v after %d requests, want %q after none", reply, eg.sent-sent, want)
	}
}

// Answers to a forked offer, each with its own To tag, never use the room
// kept for the call's delete.
func TestEpochGateForkedAnswers(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	reqs := []dict{testOffer}
	for i := 2; i <= 4; i++ {
		answer := withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r"+strconv.Itoa(i))
		reqs = append(reqs, withKey(answer, "to-tag", "t"+strconv.Itoa(i)))
	}
	reqs = append(reqs, withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r5"))
	for _, req := range reqs {
		if reply := ask(t, k, g, string(encodeNG("k1", req))); !strings.HasPrefix(reply, "k1 d6:result2:ok") {
			t.Errorf("%s %s: reply %q", req[0].val, value(req, "dra-request-id"), reply)
			continue
		}
		receive(t, got)
	}
}

// otherBranch is the second branch of testBranch's INVITE.
const otherBranch = "z9hG4bKb5a.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.0"

// forkRequests returns the offers of a call forked to otherBranch and
// testBranch, testBranch's answer, and a delete of otherBranch.
func forkRequests() (offers []dict, answer, del dict) {
	offers = []dict{withKey(testOffer, "via-branch", otherBranch),
		withKey(withKey(testOffer, "via-branch", testBranch), "dra-request-id", "r2")}
	answer = withKey(withKey(withKey(offers[1], "command", "answer"), "to-tag", "t1"), "dra-request-id", "r3")
	del = withKey(withKey(withKey(offers[0], "command", "delete"), "sdp", nil), "dra-request-id", "r4")
	return offers, answer, del
}

// Once a branch of a forked call is answered, a delete that names another
// branch goes to RTPengine once, and the call goes on: its re-INVITEs and
// its own delete still go through.
func TestEpochGateBranchDelete(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	const ok, outcome = " d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne", " d6:result2:oke"
	offers, answer, del := forkRequests()
	reinvite := withKey(withKey(testOffer, "to-tag", "t1"), "dra-request-id", "r6")
	for _, c := range []struct {
		name string
		req  dict
		sent bool
	}{
		{"offer", offers[0], true},
		{"second offer", offers[1], true},
		{"answer", answer, true},
		{"branch delete", del, true},
		{"branch delete from a reply", withKey(del, "sip-message-type", "sip_reply"), false},
		{"branch delete again", withKey(del, "dra-request-id", "r5"), false},
		{"re-INVITE offer", reinvite, true},
		{"re-INVITE answer", withKey(withKey(reinvite, "command", "answer"), "dra-request-id", "r7"), true},
		{"delete", withKey(withKey(del, "via-branch", nil), "dra-request-id", "r8"), true},
		{"branch delete after it", withKey(del, "dra-request-id", "r9"), false},
	} {
		want := "k1" + ok
		if !c.sent {
			want = "k1" + outcome
		}
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, want)
		}
		if !c.sent {
			continue
		}
		ng := slices.DeleteFunc(slices.Clone(c.req), func(e entry) bool { return strings.HasPrefix(e.key, "dra-") })
		if sent, want := receive(t, got), string(encodeNG("", ng)); !strings.HasSuffix(sent, want) {
			t.Errorf("%s: backend got %q, want %q", c.name, sent, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

// Kamailio gets RTPengine's whole reply to a delete once. For a later copy
// the gate keeps the outcome alone, as a reply with the call's statistics
// for each ended call would fill the memory.
func TestEpochGateDeleteOutcome(t *testing.T) {
	offers, answer, bdel := forkRequests()
	del := withKey(bdel, "via-branch", nil)
	for _, tc := range []struct{ name, reply, outcome string }{
		{"accepted", deleteReply(ssrcReported), "d6:result2:oke"},
		{"warning", "d6:result2:ok4:tagsde7:warning7:no calle", "d6:result2:ok7:warning7:no calle"},
		{"refused", "d12:error-reason4:busy6:result5:error4:tagsdee", "d12:error-reason4:busy6:result5:errore"},
	} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke", "delete": tc.reply})
		eg := testEpochGate(t, gateSide)
		go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
		for _, req := range []dict{offers[0], offers[1], answer} {
			ask(t, k, g, string(encodeNG("k1", req)))
		}
		for _, c := range []struct {
			name string
			req  dict
			want string
		}{
			{"branch delete", bdel, tc.reply},
			{"its copy", bdel, tc.outcome},
			{"branch delete with another ID", withKey(bdel, "dra-request-id", "r5"), tc.outcome},
			{"delete", withKey(del, "dra-request-id", "r6"), tc.reply},
			{"its copy", withKey(del, "dra-request-id", "r6"), tc.outcome},
			{"delete with another ID", withKey(del, "dra-request-id", "r7"), tc.outcome},
		} {
			if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != "k1 "+c.want {
				t.Errorf("%s: %s: reply %q, want %q", tc.name, c.name, reply, "k1 "+c.want)
			}
		}
	}
}

// RTPengine deletes a branch only by the via-branch of an offer it took,
// else the caller's side and with it the call; and the gate keeps every
// answered branch. So the gate refuses a branch delete before an answer,
// or one of a branch never offered or answered. An answer that names no
// branch answers none, and a query may still name a deleted branch.
func TestEpochGateBranchDeleteRefused(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke", "delete": "d6:result2:oke", "query": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	offers, answer, del := forkRequests()
	refused := func(reason string) string { return refusal("k1", reason) }
	for _, c := range []struct {
		name string
		req  dict
		want string
	}{
		{"with a to-tag", withKey(del, "to-tag", "t1"), refused("delete with via-branch and to-tag not allowed")},
		{"of a call never offered", withKey(del, "call-id", "c9"), refused(`branch delete for call-id "c9", which this epoch never saw`)},
		{"offer", offers[0], "k1 d6:result2:oke"},
		{"second offer", offers[1], "k1 d6:result2:oke"},
		{"answer of no branch", withKey(withKey(answer, "via-branch", nil), "dra-request-id", "r7"), "k1 d6:result2:oke"},
		{"before an answer", del, refused(`delete of via-branch "` + otherBranch + `", while no other branch is answered`)},
		{"answer", answer, "k1 d6:result2:oke"},
		{"of the answered branch", withKey(del, "via-branch", testBranch), refused(`delete of via-branch "` + testBranch + `", while no other branch is answered`)},
		{"of another branch", withKey(del, "via-branch", "z9hG4bKb5a.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.3"),
			refused(`delete of via-branch "z9hG4bKb5a.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.3", which no offer reached`)},
		{"branch delete", withKey(del, "dra-request-id", "r5"), "k1 d6:result2:oke"},
		{"its request ID on another branch", withKey(withKey(del, "dra-request-id", "r5"), "via-branch", testBranch),
			refused(`request ID "r5" reused with other content`)},
		{"offer of the deleted branch", withKey(offers[0], "dra-request-id", "r6"), refused("offer for a via-branch already deleted")},
		{"query of the deleted branch", withKey(withKey(del, "command", "query"), "dra-request-id", "r8"), "k1 d6:result2:oke"},
	} {
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	var cmds []string
	for len(got) > 0 {
		d := <-got
		cmds = append(cmds, value(d, "command")+" "+value(d, "via-branch"))
	}
	want := []string{"offer " + otherBranch, "offer " + testBranch, "answer ", "answer " + testBranch, "delete " + otherBranch, "query " + otherBranch}
	if !slices.Equal(cmds, want) {
		t.Errorf("backend got %q, want %q", cmds, want)
	}
}

// A branch whose offer RTPengine refused is not deleted by its via-branch.
func TestEpochGateBranchOfFailedOffer(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, map[string]string{"offer": "d6:result5:errore", "answer": "d6:result2:oke", "delete": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	offers, answer, del := forkRequests()
	for _, req := range []dict{offers[0], offers[1], answer} {
		ask(t, k, g, string(encodeNG("k1", req)))
		receive(t, got)
	}
	want := refusal("k1", `delete of via-branch "`+otherBranch+`", which no offer reached`)
	if reply := ask(t, k, g, string(encodeNG("k1", del))); reply != want {
		t.Errorf("branch delete: reply %q, want %q", reply, want)
	}
	if len(got) != 0 {
		t.Errorf("backend got %v", <-got)
	}
}

// A branch delete still queued at its deadline is not sent, unlike the
// call's delete: the call goes on, and Kamailio's next copy is sent.
func TestEpochGateBranchDeleteNotSent(t *testing.T) {
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke", "delete": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	offers, answer, del := forkRequests()
	reinvite := withKey(withKey(testOffer, "to-tag", "t1"), "dra-request-id", "r6")
	for i, d := range []dict{offers[0], offers[1], answer, del, del, reinvite} {
		req := &ngRequest{v: d, send: func(any) {}}
		// The timer took the first delete at its deadline.
		if i == 3 {
			req.take()
		}
		if err := eg.handle(req); err != nil {
			t.Fatalf("%s %s: %v", value(d, "command"), value(d, "dra-request-id"), err)
		}
	}
	var cmds []string
	for len(got) > 0 {
		d := <-got
		cmds = append(cmds, value(d, "command")+" "+value(d, "via-branch"))
	}
	want := []string{"offer " + otherBranch, "offer " + testBranch, "answer " + testBranch, "delete " + otherBranch, "offer "}
	if !slices.Equal(cmds, want) {
		t.Errorf("backend got %q, want %q", cmds, want)
	}
}

// Branch deletes take their records from the call's room, so the room
// kept for the call's delete is whole after them, also in a full journal.
func TestEpochGateBranchDeleteRoom(t *testing.T) {
	gateSide, backend := net.Pipe()
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke", "delete": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	// Room for the call and for the re-INVITE room its second offer reserves.
	j := &countedJournal{eg.journal, recordsPerCall + recordsPerReinvite}
	eg.journal = j
	const third = "z9hG4bKb5a.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.3"
	offers, answer, del := forkRequests()
	reqs := []dict{offers[0], withKey(withKey(offers[0], "via-branch", third), "dra-request-id", "r5"), offers[1], answer,
		del, withKey(withKey(del, "via-branch", third), "dra-request-id", "r6"), withKey(withKey(del, "via-branch", nil), "dra-request-id", "r7")}
	for i, d := range reqs {
		// Other calls took the room that the requests gave back.
		if i == len(reqs)-1 {
			j.room = 0
		}
		var reply any
		if err := eg.handle(&ngRequest{v: d, send: func(v any) { reply = v }}); err != nil {
			t.Fatalf("%s %s: %v", value(d, "command"), value(d, "dra-request-id"), err)
		}
		if !accepted(reply) {
			t.Errorf("%s %s: reply %v, want ok", value(d, "command"), value(d, "dra-request-id"), reply)
		}
	}
}

// A re-INVITE reserves room for its offer and answer and for both sent
// again after it fails.
func TestReserveReinvite(t *testing.T) {
	gateSide, _ := net.Pipe()
	eg := testEpochGate(t, gateSide)
	// Room for the epoch's records, a call and a re-INVITE, and less than one more.
	j, err := journal.Create(filepath.Join(t.TempDir(), "journal"), (2+recordsPerCall+12+1)*journal.MaxRecord-1)
	if err != nil {
		t.Fatal(err)
	}
	eg.journal = j
	for _, cmd := range []string{"offer", "offer"} {
		if err := eg.reserve(cmd, "c1"); err != nil {
			t.Fatalf("reserve %s: %v", cmd, err)
		}
	}
	if err := j.Reserve(1); !errors.Is(err, journal.ErrFull) {
		t.Errorf("room left after a call and a re-INVITE: %v, want %v", err, journal.ErrFull)
	}
}

// countedJournal has room for a number of records, whatever their size.
type countedJournal struct {
	ngJournal
	room int
}

func (j *countedJournal) Reserve(n int) error {
	if n > j.room {
		return journal.ErrFull
	}
	j.room -= n
	return j.ngJournal.Reserve(n)
}

func (j *countedJournal) Release(n int) {
	j.room += n
	j.ngJournal.Release(n)
}

// After a rejected re-INVITE Kamailio sends the call's last offer and
// answer again, from the room the re-INVITE reserved; an offer after an
// answer, or past that room, reserves its own.
func TestEpochGateReinviteRoom(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmds []string
		full bool // the last request finds the journal full
	}{
		{"restore", []string{"offer", "answer", "offer", "offer", "answer"}, false},
		{"re-INVITE after a restore", []string{"offer", "answer", "offer", "offer", "answer", "offer"}, true},
		{"re-INVITE after an answered one", []string{"offer", "answer", "offer", "answer", "offer"}, true},
		{"offers past the room", []string{"offer", "answer", "offer", "offer", "offer", "offer"}, true},
		{"restore after a refused rollback", []string{"offer", "answer", "offer", "rollback", "offer", "answer"}, false},
	} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		got := make(chan string, len(tc.cmds))
		pipeBackend(t, backend, got)
		eg := testEpochGate(t, gateSide)
		eg.journal = &countedJournal{eg.journal, recordsPerCall + recordsPerReinvite}
		go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
		for i, cmd := range tc.cmds {
			id := "r" + strconv.Itoa(i+1)
			req, want := withKey(testOffer, "command", cmd), "k1 d6:result2:ok"
			if cmd == "rollback" {
				// RTPengine answers ok without rolled-back.
				req, want = testRollback, refusal("k1", "nothing rolled back")
			}
			reply := ask(t, k, g, string(encodeNG("k1", withKey(req, "dra-request-id", id))))
			if tc.full && i == len(tc.cmds)-1 {
				want = refusal("k1", "journal: full")
			}
			if !strings.HasPrefix(reply, want) {
				t.Errorf("%s: %s %s: reply %q, want %q", tc.name, cmd, id, reply, want)
				break
			}
		}
	}
}

// RTPengine has no call that no offer of this epoch reached, so a delete
// for it gets ok without being sent, and the call-id takes nothing more.
func TestEpochGateDeleteBeforeOffer(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	del := dict{{"command", "delete"}, {"call-id", "c5"}, {"from-tag", "f5"},
		{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r5"}}
	for _, c := range []struct {
		name string
		req  dict
		want string
	}{
		{"delete", del, "k1 d6:result2:oke"},
		{"delete again", withKey(del, "dra-request-id", "r6"), "k1 d6:result2:oke"},
		{"offer after it", withKey(withKey(testOffer, "call-id", "c5"), "dra-request-id", "r7"),
			refusal("k1", "offer for a call-id already deleted")},
		{"query after it", withKey(withKey(del, "command", "query"), "dra-request-id", "r8"),
			refusal("k1", "query for a call-id already deleted")},
	} {
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	if reply := ask(t, k, g, string(encodeNG("k2", testOffer))); !strings.HasPrefix(reply, "k2 d6:result2:ok") {
		t.Errorf("offer of another call: reply %q", reply)
	}
	// The offer of the other call is the first request RTPengine got.
	if sent := receive(t, got); !strings.Contains(sent, "7:call-id2:c1") {
		t.Errorf("backend got %q first", sent)
	}
}

// A call-id whose delete came before any offer is refused for unofferedFor
// after its last delete and then forgotten: its next offer is a new call's,
// with a delete of its own.
func TestEpochGateUnofferedForgotten(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 8)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	// The gate reads the clock in its own goroutine.
	start, since := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), atomic.Int64{}
	eg.now = func() time.Time { return start.Add(time.Duration(since.Load())) }
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	const again = unofferedFor - time.Second          // when the second delete comes
	const branch = again + unofferedFor - time.Second // when the branch delete comes
	const over = branch + unofferedFor
	bdel := withKey(withKey(del, "via-branch", testBranch), "dra-request-id", "r7")
	for _, c := range []struct {
		name  string
		after time.Duration // since the start
		req   dict
		want  string // the reply's start
		calls int    // kept after it
		sent  int    // to RTPengine by then
	}{
		{"delete", 0, del, "k1 d6:result2:oke", 1, 0},
		{"delete again", again, withKey(del, "dra-request-id", "r4"), "k1 d6:result2:oke", 1, 0},
		{"offer after the first delete's time", unofferedFor, testOffer, refusal("k1", "offer for a call-id already deleted"), 1, 0},
		{"branch delete", branch, bdel, "k1 d6:result2:oke", 1, 0},
		{"branch delete sent again", branch, bdel, "k1 d6:result2:oke", 1, 0},
		{"offer", over - time.Millisecond, testOffer, refusal("k1", "offer for a call-id already deleted"), 1, 0},
		{"delete of another call", over, withKey(withKey(del, "call-id", "c9"), "dra-request-id", "r9"), "k1 d6:result2:oke", 1, 0},
		{"offer once forgotten", over, testOffer, "k1 d6:result2:ok", 2, 1},
		{"its delete", over, withKey(del, "dra-request-id", "r3"), "k1 d6:result2:ok", 2, 2},
		{"its delete again", over, withKey(del, "dra-request-id", "r5"), "k1 d6:result2:ok", 2, 2},
		{"offer after it", over + unofferedFor, withKey(testOffer, "dra-request-id", "r6"), refusal("k1", "offer for a call-id already deleted"), 1, 2},
	} {
		since.Store(int64(c.after))
		reply := ask(t, k, g, string(encodeNG("k1", c.req)))
		eg.mu.Lock()
		calls := len(eg.calls)
		eg.mu.Unlock()
		if !strings.HasPrefix(reply, c.want) || calls != c.calls || len(got) != c.sent {
			t.Errorf("%s: reply %q, %d calls, %d sent; want %q, %d, %d", c.name, reply, calls, len(got), c.want, c.calls, c.sent)
		}
	}
}

// RTPengine gets one delete per call-id; a later one gets its outcome. After
// the delete, an offer or answer with a new request ID is refused, while a
// query and a repeat of an earlier request still are answered.
func TestEpochGateOneDelete(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	const ok = " d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	for _, c := range []struct {
		name string
		req  dict
		want string
	}{
		{"offer", testOffer, "k1" + ok},
		{"delete", del, "k1" + ok},
		{"delete from the timer", withKey(del, "dra-request-id", "r3"), "k1 d6:result2:oke"},
		{"answer", withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r4"), refusal("k1", "answer for a call-id already deleted")},
		{"re-INVITE offer", withKey(testOffer, "dra-request-id", "r5"), refusal("k1", "offer for a call-id already deleted")},
		{"offer again", testOffer, "k1" + ok},
		{"query", withKey(withKey(testOffer, "command", "query"), "dra-request-id", "r6"), "k1" + ok},
	} {
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	for _, want := range []string{"offer", "delete", "query"} {
		if sent := receive(t, got); !strings.Contains(sent, "7:command"+strconv.Itoa(len(want))+":"+want) {
			t.Errorf("backend got %q, want the %s", sent, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

// Kamailio sends an answer or a query only for a call whose offer came to
// this gate, so one for a call-id the epoch never saw means the gate lost
// its state: the gate ends and sends nothing.
func TestEpochGateLostState(t *testing.T) {
	for _, cmd := range []string{"answer", "query"} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		got := make(chan string, 1)
		pipeBackend(t, backend, got)
		eg := testEpochGate(t, gateSide)
		done := make(chan error, 1)
		go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
		if _, err := k.WriteTo(encodeNG("k1", withKey(testOffer, "command", cmd)), g.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "state is lost") {
				t.Errorf("%s: gate ended with %v", cmd, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: gate went on", cmd)
		}
		if len(got) != 0 {
			t.Errorf("%s: backend got %q", cmd, <-got)
		}
	}
}

// An answer for a call-id whose delete came before any offer is refused, and
// once the gate has forgotten the call-id it ends the gate too: no offer of
// it was accepted here, unless the gate lost its state.
func TestEpochGateAnswerOfForgotten(t *testing.T) {
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, nil)
	eg := testEpochGate(t, gateSide)
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	eg.now = func() time.Time { return now }
	handle := func(cmd string) (reply any, err error) {
		err = eg.handle(&ngRequest{v: withKey(withKey(testOffer, "command", cmd), "dra-request-id", cmd), send: func(v any) { reply = v }})
		return reply, err
	}
	if reply, err := handle("delete"); err != nil || !accepted(reply) {
		t.Fatalf("delete: %v, %v", reply, err)
	}
	now = now.Add(unofferedFor - time.Millisecond)
	if reply, err := handle("answer"); err != nil || !reflect.DeepEqual(reply, errorReply(errors.New("answer for a call-id already deleted"))) {
		t.Errorf("answer: %v, %v; want a refusal", reply, err)
	}
	now = now.Add(time.Millisecond)
	if _, err := handle("answer"); err == nil || !strings.Contains(err.Error(), "state is lost") {
		t.Errorf("answer once forgotten: %v, want the end of the gate", err)
	}
	if len(got) != 0 {
		t.Errorf("backend got %v", <-got)
	}
}

// An answer's reply stays for 64 x T1 after its call's delete, for the
// callee's 2xx sent again; after that the answer counts as new and is
// refused. The delete's outcome stays.
func TestEpochGatePurge(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 8)
	pipeBackend(t, backend, got)
	eg := testEpochGate(t, gateSide)
	// The gate reads the clock in its own goroutine.
	start, since := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), atomic.Int64{}
	eg.now = func() time.Time { return start.Add(time.Duration(since.Load())) }
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()

	const ok = " d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	answer := withKey(withKey(withKey(testOffer, "command", "answer"), "dra-request-id", "r2"), "to-tag", "t2")
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r3")
	for _, c := range []struct {
		name  string
		after time.Duration // since the start
		req   dict
		want  string
	}{
		{"offer", 0, testOffer, "k1" + ok},
		{"answer", 0, answer, "k1" + ok},
		{"delete", 0, del, "k1" + ok},
		{"answer again", purgeAfter - time.Millisecond, answer, "k1" + ok},
		{"answer after the purge", purgeAfter, answer, refusal("k1", "answer for a call-id already deleted")},
		{"delete again", time.Hour, del, "k1 d6:result2:oke"},
	} {
		since.Store(int64(c.after))
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	if len(got) != 3 {
		t.Errorf("backend got %d requests, want the offer, answer and delete", len(got))
	}
}

func TestExchangeDropsOtherCookies(t *testing.T) {
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	go func() {
		_, _ = backend.Read(make([]byte, 64))
		_, _ = io.WriteString(backend, "x1 d6:result2:oke"+"e1 d6:result4:ponge")
	}()
	b := ngBackend{gateSide, bufio.NewReader(gateSide), slog.New(slog.NewTextHandler(io.Discard, nil))}
	reply, err := b.exchange("e1", encodeNG("e1", dict{{"command", "ping"}}))
	if want := (dict{{"result", "pong"}}); err != nil || !reflect.DeepEqual(reply, want) {
		t.Errorf("reply %#v, %v; want %#v", reply, err, want)
	}
}

// The barrier holds once admission is closed, every call the epoch offered
// has ended in the journal and RTPengine lists no call.
func TestEpochGateBarrier(t *testing.T) {
	ok, warned := dict{{"result", "ok"}}, dict{{"result", "ok"}, {"warning", "Call-ID not found or tags didn't match"}}
	empty := "d5:callsle6:result2:oke"
	for _, c := range []struct {
		name   string
		closed bool
		calls  map[string]*callState
		list   string
		pass   bool
	}{
		{"admission open", false, nil, empty, false},
		{"RTPengine has a call", true, nil, "d5:callsl2:c1e6:result2:oke", false},
		{"list refused", true, nil, "d6:result5:errore", false},
		{"list refused, no call in it", true, nil, "d5:callsle6:result5:errore", false},
		{"ok without calls", true, nil, "d6:result2:oke", false},
		{"call not deleted", true, map[string]*callState{"c1": {offered: true}}, empty, false},
		{"delete with a warning", true, map[string]*callState{"c1": {offered: true, deleted: warned}}, empty, false},
		{"tombstone", true, map[string]*callState{"c1": {offered: true, deleted: ok, tombstone: true}}, empty, false},
		{"all ended", true, map[string]*callState{"c1": {offered: true, deleted: ok}, "c2": {offered: true, deleted: warned, gone: true},
			"c3": {deleted: ok}}, empty, true},
	} {
		gateSide, backend := net.Pipe()
		lists := make(chan dict, 4)
		go func() {
			r := bufio.NewReader(backend)
			for {
				cookie, v, err := readNG(r)
				if err != nil {
					return
				}
				lists <- v.(dict)
				if _, err := io.WriteString(backend, cookie+" "+c.list); err != nil {
					return
				}
			}
		}()
		eg := testEpochGate(t, gateSide)
		eg.closed = c.closed
		maps.Copy(eg.calls, c.calls)
		eg.mu.Lock()
		answer, pass, err := eg.barrier(129)
		eg.mu.Unlock()
		if err != nil || pass != c.pass {
			t.Errorf("%s: barrier %v, %v; want %v", c.name, pass, err, c.pass)
		}
		if c.closed && answer != c.list {
			t.Errorf("%s: answer %q, want %q", c.name, answer, c.list)
		}
		if c.closed {
			if l := receive(t, lists); !reflect.DeepEqual(l, dict{{"command", "list"}, {"limit", int64(129)}}) {
				t.Errorf("%s: backend got %v", c.name, l)
			}
		}
		_ = backend.Close()
	}
}

// barrierGate returns a gate whose admission is closed, with one open
// call c1, served on a UDP socket, and the requests its backend got,
// which answers list and query as given, and its journal's path.
func barrierGate(t *testing.T, list, query string, deleted any) (*epochGate, *net.UDPConn, <-chan dict, string) {
	t.Helper()
	g := udp(t)
	gateSide, backend := net.Pipe()
	got := commandBackend(t, backend, map[string]string{"list": list, "query": query, "delete": "d6:result2:oke"})
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	if err := j.Reserve(recordsPerCall); err != nil {
		t.Fatal(err)
	}
	eg.journal, eg.closed = j, true
	eg.calls["c1"] = &callState{offered: true, deleted: deleted, deleteRoom: recordsPerDelete + 1}
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	return eg, g, got, path
}

// overReply is a reply over maxReply, whose outcome is unknown.
var overReply = "d6:result2:ok3:sdp" + strconv.Itoa(maxReply) + ":" + strings.Repeat("x", maxReply) + "e"

const unknownCall, emptyList = "d6:result5:error12:error-reason15:Unknown call-ide", "d5:callsle6:result2:oke"

// A call RTPengine dropped on its own, with no delete, ends in the journal
// once its query and the list both miss it.
func TestEpochGateDropped(t *testing.T) {
	warned := dict{{"result", "ok"}, {"warning", "Call-ID not found or tags didn't match"}}
	for _, c := range []struct {
		name, list, query string
		limit             int64
		deleted           any
		kind              journal.Kind // of the record written, 0 for none
	}{
		{"dropped", emptyList, unknownCall, 129, nil, journal.Dropped},
		{"still listed", "d5:callsl2:c1e6:result2:oke", unknownCall, 129, nil, 0},
		{"list full", "d5:callsl2:c9e6:result2:oke", unknownCall, 1, nil, 0},
		{"query finds it", emptyList, "d6:result2:oke", 129, nil, 0},
		{"query's reply too large", emptyList, overReply, 129, nil, 0},
		{"gone after a delete", emptyList, unknownCall, 129, warned, journal.Gone},
	} {
		t.Run(c.name, func(t *testing.T) {
			eg, _, got, path := barrierGate(t, c.list, c.query, c.deleted)
			eg.mu.Lock()
			answer, pass, err := eg.barrier(c.limit)
			eg.mu.Unlock()
			if want := c.kind != 0; err != nil || pass != want || answer != c.list {
				t.Errorf("barrier %q, %v, %v; want %q, %v", answer, pass, err, c.list, want)
			}
			if l := receive(t, got); value(l, "command") != "list" {
				t.Errorf("backend got %v first, want a list", l)
			}
			// A call the list shows, or a full page, needs no query.
			if listed := c.limit == 1 || strings.Contains(c.list, "2:c1"); listed == (len(got) != 0) {
				t.Errorf("listed %v, %d more requests", listed, len(got))
			} else if !listed && value(receive(t, got), "call-id") != "c1" {
				t.Error("no query of c1")
			}
			rs, err := journal.Records(path)
			if err != nil || c.kind == 0 && len(rs) != 0 || c.kind != 0 && (len(rs) != 1 || rs[0].Kind != c.kind || rs[0].CallID != "c1") {
				t.Errorf("journal %+v, %v; want one record of kind %d", rs, err, c.kind)
			}
		})
	}
}

// Every call counts for the barrier, whichever the map gives last: one that
// RTPengine has and a tombstone each keep it from holding.
func TestEpochGateBarrierEveryCall(t *testing.T) {
	ok := dict{{"result", "ok"}}
	for _, c := range []struct {
		name, query string // the query's reply for c1
		c2          callState
	}{
		{"c2 ended, c1 not", "d6:result2:oke", callState{offered: true, deleted: ok}},
		{"c1 dropped, c2 a tombstone", unknownCall, callState{offered: true, deleted: ok, tombstone: true}},
	} {
		// The map gives c1 last in about one round of eight.
		for range 200 {
			if !t.Run(c.name, func(t *testing.T) {
				eg, _, _, _ := barrierGate(t, emptyList, c.query, nil)
				eg.calls["c2"] = &c.c2
				if _, _, drained, err := eg.drained(129); drained || err != nil {
					t.Errorf("drained %v, %v; want no drain", drained, err)
				}
			}) {
				break
			}
		}
	}
}

// A list too large to keep tells nothing: the gate seals nothing and goes on.
func TestEpochGateBarrierListOver(t *testing.T) {
	eg, _, _, path := barrierGate(t, overReply, unknownCall, dict{{"result", "ok"}})
	if _, answer, ok, err := eg.drained(129); answer != "" || ok || err != nil {
		t.Errorf("drained: %q, %v, %v; want no drain and no error", answer, ok, err)
	}
	if rs, err := journal.Records(path); err != nil || len(rs) != 0 || eg.sealed {
		t.Errorf("journal %+v, %v, sealed %v; want no record", rs, err, eg.sealed)
	}
}

// An NG request that comes during the barrier's queries waits for one
// query, not all of them, and is answered within its deadline.
func TestEpochGateBarrierLetsRequestsIn(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	queried := make(chan struct{}, 8)
	go func() {
		r := bufio.NewReader(backend)
		for {
			cookie, v, err := readNG(r)
			if err != nil {
				return
			}
			reply := emptyList
			if value(v.(dict), "command") == "query" {
				queried <- struct{}{}
				time.Sleep(200 * time.Millisecond)
				reply = "d6:result2:oke"
			}
			if _, err := io.WriteString(backend, cookie+" "+reply); err != nil {
				return
			}
		}
	}()
	eg := testEpochGate(t, gateSide)
	eg.deadline, eg.closed = ngDeadline, true
	for _, call := range []string{"c1", "c2", "c3", "c4"} {
		eg.calls[call] = &callState{offered: true}
	}
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	done := make(chan error, 1)
	go func() {
		_, _, _, err := eg.drained(129)
		done <- err
	}()
	receive(t, queried)
	if reply := ask(t, k, g, string(encodeNG("k1", dict{{"command", "ping"}}))); reply != "k1 d6:result4:ponge" {
		t.Errorf("ping during the barrier: reply %q", reply)
	}
	if err := receive(t, done); err != nil {
		t.Errorf("drained: %v", err)
	}
}

func TestOpenCalls(t *testing.T) {
	ok := dict{{"result", "ok"}}
	g := &epochGate{calls: map[string]*callState{
		"ringing":      {offered: true, answering: true},
		"answered":     {offered: true},
		"not deleted":  {offered: true, deleted: dict{{"result", "error"}}},
		"deleted":      {offered: true, answering: true, deleted: ok},
		"gone":         {offered: true, answering: true, gone: true},
		"only deleted": {deleted: ok},
		"no offer":     {},
	}}
	if calls, unanswered := g.openCalls(); calls != 3 || unanswered != 1 {
		t.Errorf("openCalls() = %d, %d, want 3, 1", calls, unanswered)
	}
}

// A round whose list took longer than barrierHold still asks for one of
// the calls the list missed. The other, not asked for, keeps the barrier
// from holding, though the first is gone.
func TestEpochGateBarrierSlowList(t *testing.T) {
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	queries := make(chan any, 2)
	go func() {
		r := bufio.NewReader(backend)
		for {
			cookie, v, err := readNG(r)
			if err != nil {
				return
			}
			reply := unknownCall
			if value(v.(dict), "command") == "list" {
				time.Sleep(barrierHold)
				reply = emptyList
			} else {
				queries <- value(v.(dict), "call-id")
			}
			if _, err := io.WriteString(backend, cookie+" "+reply); err != nil {
				return
			}
		}
	}()
	eg := testEpochGate(t, gateSide)
	eg.closed = true
	for _, call := range []string{"c1", "c2"} {
		if err := eg.journal.Reserve(1); err != nil {
			t.Fatal(err)
		}
		eg.calls[call] = &callState{offered: true, deleteRoom: 1}
	}
	eg.mu.Lock()
	defer eg.mu.Unlock()
	if _, pass, err := eg.barrier(129); pass || err != nil || len(queries) != 1 {
		t.Errorf("barrier %v, %v after %d queries; want no pass after 1", pass, err, len(queries))
	}
}

// An RTPengine that does not answer the list holds the gate for the
// deadline and the drain, no longer.
func TestEpochGateBarrierListHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gateSide, backend := net.Pipe()
		defer func() { _ = backend.Close() }()
		go func() { _, _ = io.Copy(io.Discard, backend) }()
		eg := testEpochGate(t, gateSide)
		eg.closeAdmission()
		start := time.Now()
		_, _, ok, err := eg.drained(129)
		if took := time.Since(start); ok || !errors.Is(err, os.ErrDeadlineExceeded) || took != eg.deadline+eg.drain {
			t.Errorf("drained: %v, %v after %v; want %v after %v", ok, err, took, os.ErrDeadlineExceeded, eg.deadline+eg.drain)
		}
	})
}

// Once a call is dropped, the gate answers its delete and refuses what
// would bring it back, and RTPengine and the journal see neither.
func TestEpochGateAfterDropped(t *testing.T) {
	eg, g, got, path := barrierGate(t, emptyList, unknownCall, nil)
	eg.mu.Lock()
	_, pass, err := eg.barrier(129)
	eg.mu.Unlock()
	if !pass || err != nil {
		t.Fatalf("barrier %v, %v", pass, err)
	}
	receive(t, got) // list
	receive(t, got) // query
	k := udp(t)
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	if reply := ask(t, k, g, string(encodeNG("k1", del))); reply != "k1 d6:result2:oke" {
		t.Errorf("delete: reply %q", reply)
	}
	answerReq := withKey(withKey(withKey(testOffer, "command", "answer"), "to-tag", "t1"), "dra-request-id", "r3")
	if reply, want := ask(t, k, g, string(encodeNG("k2", answerReq))), refusal("k2", "answer for a call-id already deleted"); reply != want {
		t.Errorf("answer: reply %q, want %q", reply, want)
	}
	if rs, _ := journal.Records(path); len(got) != 0 || len(rs) != 1 {
		t.Errorf("after the drop: backend got %d more requests, journal %d records", len(got), len(rs))
	}
}

// Once the barrier holds, the gate seals its journal in the same step;
// after that it sends nothing more and writes nothing more.
func TestEpochGateSeal(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	empty := "d5:callsle6:result2:oke"
	got := commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "delete": "d6:result2:oke", "list": empty})
	eg := testEpochGate(t, gateSide)
	path := filepath.Join(t.TempDir(), "journal")
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	eg.journal = j
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
	for _, req := range []dict{testOffer, del} {
		if reply := ask(t, k, g, string(encodeNG("k1", req))); reply != "k1 d6:result2:oke" {
			t.Fatalf("%s: reply %q", value(req, "command"), reply)
		}
	}
	eg.closeAdmission()
	seal, answer, ok, err := eg.drained(129)
	if err != nil || !ok || answer != empty || seal.Kind != journal.Seal || seal.ID != testEpoch {
		t.Fatalf("drained: %+v, %q, %v, %v", seal, answer, ok, err)
	}
	if on, err := journal.Sealed(path); err != nil || on != seal {
		t.Errorf("journal's seal %+v, %v; want %+v", on, err, seal)
	}
	for range 3 {
		receive(t, got) // offer, delete, list
	}
	sealed := refusal("k1", "journal sealed: the relay drained")
	for _, c := range []struct {
		name string
		req  dict
		want string
	}{
		{"ping", dict{{"command", "ping"}}, "k1 d6:result4:ponge"},
		{"the delete again", del, "k1 d6:result2:oke"},
		{"another delete of the call", withKey(del, "dra-request-id", "r4"), "k1 d6:result2:oke"},
		{"delete of a call never offered", withKey(withKey(del, "call-id", "c5"), "dra-request-id", "r5"), "k1 d6:result2:oke"},
		{"re-INVITE", withKey(testOffer, "dra-request-id", "r6"), sealed},
		{"query", withKey(withKey(testOffer, "command", "query"), "dra-request-id", "r7"), sealed},
		{"answer of a call never offered", withKey(withKey(withKey(testOffer, "command", "answer"), "call-id", "c8"), "dra-request-id", "r8"), sealed},
		{"new call", withKey(withKey(testOffer, "call-id", "c9"), "dra-request-id", "r9"), sealed},
	} {
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	if on, err := journal.Sealed(path); err != nil || on != seal || len(got) != 0 {
		t.Errorf("after the seal: journal's seal %+v, %v; backend got %d more requests", on, err, len(got))
	}
}

// A gate that a request ended does not seal its journal, so that the
// termination can still go there. One that only refused a request does.
func TestEpochGateDrainedAfterEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  dict
		ends bool
	}{
		{"query of a call never seen", withKey(testOffer, "command", "query"), true},
		{"request too long", withKey(testOffer, "sdp", strings.Repeat("x", maxRequest)), false},
	} {
		gateSide, backend := net.Pipe()
		commandBackend(t, backend, map[string]string{"list": emptyList})
		eg := testEpochGate(t, gateSide)
		cause := eg.handle(&ngRequest{v: tc.req, send: func(any) {}})
		if cause == nil {
			t.Fatalf("%s: handle returned no error", tc.name)
		}
		eg.closeAdmission()
		_, _, ok, err := eg.drained(129)
		if ok == tc.ends || errors.Is(err, cause) != tc.ends {
			t.Errorf("%s: drained: %v, %v after %v; want sealed %v", tc.name, ok, err, cause, !tc.ends)
		}
	}
}

// Without the seal on disk the gate is not drained.
func TestEpochGateSealFails(t *testing.T) {
	eg, _, _, _ := barrierGate(t, emptyList, unknownCall, dict{{"result", "ok"}})
	_ = eg.journal.(*journal.Journal).Close()
	if _, _, ok, err := eg.drained(129); ok || !errors.Is(err, os.ErrClosed) || eg.sealed {
		t.Errorf("drained: %v, %v, sealed %v; want %v", ok, err, eg.sealed, os.ErrClosed)
	}
}

// The gate writes the termination at its serialization point, but not
// after the seal.
func TestEpochGateTerminate(t *testing.T) {
	for _, sealed := range []bool{false, true} {
		gateSide, backend := net.Pipe()
		commandBackend(t, backend, map[string]string{"list": emptyList})
		eg := testEpochGate(t, gateSide)
		path := filepath.Join(t.TempDir(), "journal")
		j, err := journal.Create(path, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = j.Close() })
		eg.journal = j
		if sealed {
			eg.closeAdmission()
			if _, _, ok, err := eg.drained(129); !ok || err != nil {
				t.Fatalf("drained: %v, %v", ok, err)
			}
		}
		if err := eg.terminate(errors.New("rtpengine exited: signal: killed")); err != nil {
			t.Errorf("sealed %v: terminate: %v", sealed, err)
		}
		rs, err := journal.Records(path)
		want := journal.Record{Seq: 1, Kind: journal.Terminated, ID: testEpoch, Result: "rtpengine exited: signal: killed"}
		if sealed {
			want = journal.Record{Seq: 1, Kind: journal.Seal, ID: testEpoch, Digest: sha256.Sum256(nil)}
		}
		if err != nil || len(rs) != 1 || rs[0] != want {
			t.Errorf("sealed %v: journal %+v, %v; want %+v alone", sealed, rs, err, want)
		}
	}
}

// openCalls and terminate take the gate's lock, as a request does, so each
// may run beside one.
func TestEpochGateBesideRequest(t *testing.T) {
	for _, step := range []func(*epochGate){
		func(g *epochGate) { g.openCalls() },
		func(g *epochGate) { _ = g.terminate(errors.New("killed")) },
	} {
		gateSide, backend := net.Pipe()
		commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke"})
		eg := testEpochGate(t, gateSide)
		var wg sync.WaitGroup
		wg.Go(func() { _ = eg.handle(&ngRequest{v: testOffer, send: func(any) {}}) })
		step(eg)
		wg.Wait()
	}
}

// FuzzCheck checks that a request the gate accepts goes on with the command
// it was checked as, and with no key the gate does not send on.
func FuzzCheck(f *testing.F) {
	offer := withKey(withKey(testOffer, "flags", []any{"track-state", "recrypt"}), "SDES", []any{sdesOnly})
	branchDel := withKey(withKey(testOffer, "command", "delete"), "via-branch", testBranch)
	for _, d := range []dict{testOffer, offer, branchDel, testRollback, {{"command", "ping"}}} {
		f.Add(encodeNG("1", d))
	}
	epoch, err := ids.ParseEpochID(testEpoch)
	if err != nil {
		f.Fatal(err)
	}
	g := &epochGate{claim: claimUID, epoch: epoch}
	sent := slices.Concat(ngKeys, []string{"flags", "via-branch", "SDES"})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, v, err := readNG(bufio.NewReader(bytes.NewReader(b)))
		if err != nil {
			return
		}
		cmd, id, out, err := g.check(v)
		if err != nil {
			return
		}
		want := cmd
		if cmd == branchDelete {
			want = "delete"
		}
		if got := value(out, "command"); got != want || cmd != "ping" && id == "" {
			t.Errorf("%q: checked as %q, request ID %q, sends command %q", b, cmd, id, got)
		}
		for _, e := range out {
			if !slices.Contains(sent, e.key) {
				t.Errorf("%q: sends key %q", b, e.key)
			}
		}
	})
}
