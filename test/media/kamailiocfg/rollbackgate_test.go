//go:build g0a && rtpengine263 && linux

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
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/relay"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// gateEpoch is the epoch of the gate between Kamailio and RTPengine.
const gateEpoch = "4f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"

// startGate runs relay's epoch gate of claim and gateEpoch for r, on a UDP
// socket of 127.0.0.1 that it returns; closing the socket ends the gate.
func startGate(t *testing.T, r *rtpengine, claim string) *net.UDPConn {
	t.Helper()
	return serveGate(t, dialNG(t, r), claim)
}

// dialNG returns a connection to r's TCP NG listener.
func dialNG(t *testing.T, r *rtpengine) net.Conn {
	t.Helper()
	var backend net.Conn
	if !eventually(func() bool {
		var err error
		backend, err = net.Dial("tcp4", netip.AddrPortFrom(r.IP, r.NGPort+1).String())
		return err == nil
	}) {
		t.Fatal("RTPengine does not listen for TCP NG")
	}
	t.Cleanup(func() { _ = backend.Close() })
	return backend
}

// serveGate is startGate with the gate's connection to RTPengine.
func serveGate(t *testing.T, backend net.Conn, claim string) *net.UDPConn {
	t.Helper()
	gate, _ := serveJournal(t, backend, claim, filepath.Join(t.TempDir(), "journal"), 1<<20)
	return gate
}

// serveJournal is serveGate with a journal of size bytes at path. It also
// returns a channel that gets what the gate ended with.
func serveJournal(t *testing.T, backend net.Conn, claim, path string, size int64) (*net.UDPConn, <-chan error) {
	t.Helper()
	udp := loopbackUDP(t)
	out := &gateOutput{w: t.Output()}
	log := slog.New(slog.NewTextHandler(out, nil))
	ended, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		err := relay.ServeEpochGate(udp, backend, claim, gateEpoch, path, size, log)
		log.Info("gate ended", "err", err)
		ended <- err
	}()
	t.Cleanup(func() {
		_ = udp.Close()
		<-done
		out.mu.Lock()
		defer out.mu.Unlock()
		out.w = io.Discard
	})
	return udp, ended
}

// gateOutput guards w, which the cleanup replaces: a request still queued when
// the gate ends can log at its deadline, when t.Output may be closed to writes.
type gateOutput struct {
	mu sync.Mutex
	w  io.Writer
}

func (o *gateOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.w.Write(p)
}

// loopbackUDP returns a UDP socket on 127.0.0.1.
func loopbackUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

var sdpConn, sdpAudio = regexp.MustCompile(`c=IN IP4 (\S+)\r\n`), regexp.MustCompile(`m=audio (\d+) `)

// relayAt returns where sdp, from the relay, wants the media of its side.
func relayAt(t *testing.T, sdp string) netip.AddrPort {
	t.Helper()
	c, m := sdpConn.FindStringSubmatch(sdp), sdpAudio.FindStringSubmatch(sdp)
	if c == nil || m == nil {
		t.Fatalf("no audio address in\n%s", sdp)
	}
	port, err := strconv.ParseUint(m[1], 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	return netip.AddrPortFrom(netip.MustParseAddr(c[1]), uint16(port))
}

// twoWay reports whether RTP that a sends to the relay at fromA reaches b,
// and RTP that b sends to fromB reaches a, within 10 s each.
func twoWay(a, b *net.UDPConn, fromA, fromB netip.AddrPort) bool {
	pkt := append([]byte{0x80, 0, 0, 1, 0, 0, 0, 160, 0, 0, 0, 7}, make([]byte, 160)...)
	buf := make([]byte, 2048)
	got := func(from, to *net.UDPConn, at netip.AddrPort) bool {
		return eventually(func() bool {
			_, _ = from.WriteToUDPAddrPort(pkt, at)
			_ = to.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			_, err := to.Read(buf)
			return err == nil
		})
	}
	return got(a, b, fromA) && got(b, a, fromB)
}

// With WITH_ROLLBACK and the relay's gate in front of RTPengine 26.3, a
// rejected hold re-INVITE is rolled back: the media goes on both ways
// through the same relay ports, with no restore. With the gate gone, the
// next rejection's rollback gets no reply and counts as unknown.
func TestG2RollbackThroughGate(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengine263Image)
	gate := startGate(t, r, "claim-1")
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch})
	a, b := loopbackUDP(t), loopbackUDP(t)
	port := func(c *net.UDPConn) string { return strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port) }
	caller := strings.Replace(offer, "m=audio 40000", "m=audio "+port(a), 1)
	u := newUA(t, "callee", strings.Replace(answerSDP, "m=audio 50000", "m=audio "+port(b), 1))
	c := k.dial("rollback-gate", caller, u)
	fromA, fromB := relayAt(t, c.answer), relayAt(t, string(u.next(t, "INVITE")))
	if !twoWay(a, b, fromA, fromB) {
		t.Fatal("no media both ways through the relay after the call's setup")
	}
	u.re.Store(488)
	hold := strings.Replace(caller, "a=sendrecv", "a=sendonly", 1)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Fatalf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	if n := k.value("rbk1", 1); n != "1" {
		t.Errorf("rollbacks of set 1: %s, want 1", n)
	}
	if !twoWay(a, b, fromA, fromB) {
		t.Error("no media both ways through the same relay ports after the rollback")
	}
	if got := r.commands(t, "offer"); got != 2 {
		t.Errorf("RTPengine got %d offers, want the call's and the re-INVITE's: no restore", got)
	}

	// The gate ends while the callee holds the next re-INVITE.
	u.re.Store(0)
	k.sent = func() {
		select {
		case reject := <-u.later:
			_ = gate.Close()
			reject(488)
		case <-time.After(5 * time.Second):
			t.Error("the re-INVITE did not reach the callee")
		}
	}
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Errorf("re-INVITE with the gate gone: final response %d, want the callee's 488", m.Status)
	}
	k.sent = nil
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-RESTORE-UNKNOWN rc=-6 set=1 ci=rollback-gate", 10*time.Second); err != nil {
		t.Error(err)
	}
	if n := k.value("resu", 1); n != "1" {
		t.Errorf("unknown outcomes of set 1: %s, want 1", n)
	}
	if log := k.settledLog("G4-ROLLBACK-REFUSED", "G2-RESTORE-FAILED"); log != "" {
		t.Errorf("the rollback with the gate gone counted as refused or restored:\n%s", log)
	}
}
