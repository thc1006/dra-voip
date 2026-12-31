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
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/srtp"
)

// rtpLeg is the G.711 one UA sends the relay and what the other UA gets.
type rtpLeg struct {
	name      string
	pt        uint8 // 0 for PCMU, 8 for PCMA
	sent, got []rtp.Packet
	n         atomic.Int64 // len(got)
	// seal and open are the contexts of a leg over SRTP.
	seal, open *srtp.Context
}

// run sends audio of ssrc from `from` to the relay at `at` until ctx ends.
// It records the packets of ssrc that `to` reads until 200 ms pass without
// one after that.
func (l *rtpLeg) run(ctx context.Context, from, to *net.UDPConn, at netip.AddrPort, ssrc uint32) {
	var wg sync.WaitGroup
	wg.Go(func() {
		buf := make([]byte, 2048)
		for {
			_ = to.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, err := to.Read(buf)
			if errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() == nil {
				continue
			}
			if err != nil {
				return
			}
			pkt := buf[:n]
			if l.open != nil {
				if pkt, err = l.open.Unprotect(pkt, 0); err != nil {
					continue
				}
			}
			h, payload, err := rtp.Parse(pkt)
			if err != nil || h.SSRC != ssrc {
				continue
			}
			l.got = append(l.got, rtp.Packet{At: time.Now(), PayloadType: h.PayloadType, Seq: h.Seq, Timestamp: h.Timestamp, Payload: slices.Clone(payload)})
			l.n.Add(1)
		}
	})
	payloads := inject.PCMU(1000, g0a.ToneAmplitude, 15000)
	pkts := make([][]byte, len(payloads))
	for i, p := range payloads {
		if l.pt == 8 {
			for j, b := range p {
				p[j] = g711.EncodeALaw(g711.DecodeULaw(b))
			}
		}
		pkts[i] = inject.Packet(false, uint16(i), uint32(i*inject.Samples), ssrc, p)
		pkts[i][1] = l.pt
	}
	send := func(p []byte) error {
		if l.seal != nil {
			var err error
			if p, err = l.seal.Protect(p, 0); err != nil {
				return err
			}
		}
		_, err := from.WriteToUDPAddrPort(p, at)
		return err
	}
	_ = inject.NewSender(send).Stream(ctx, pkts, func(i int, at time.Time) {
		l.sent = append(l.sent, rtp.Packet{At: at, Seq: uint16(i), Timestamp: uint32(i * inject.Samples), Payload: payloads[i]})
	})
	wg.Wait()
}

// flowing waits for a second more of media on both legs.
func flowing(ab, ba *rtpLeg) bool {
	na, nb := ab.n.Load()+50, ba.n.Load()+50
	return eventually(func() bool { return ab.n.Load() >= na && ba.n.Load() >= nb })
}

// wantAll checks that each packet the leg sent arrived once and unchanged,
// with the leg's payload type.
func (l *rtpLeg) wantAll(t *testing.T) {
	t.Helper()
	res := rtp.Compare(l.sent, l.got, rtp.G0)
	if res.Unestimable != "" || res.Lost != 0 || res.Extra != 0 || res.Receiver.Duplicates != 0 || res.Receiver.Conflicts != 0 {
		t.Errorf("%s: %+v, want no packet lost, extra, duplicated or changed", l.name, res)
	}
	if i := slices.IndexFunc(l.got, func(p rtp.Packet) bool { return p.PayloadType != l.pt }); i >= 0 {
		t.Errorf("%s: packet %d has payload type %d, want %d", l.name, i, l.got[i].PayloadType, l.pt)
	}
}

// With WITH_ROLLBACK and the relay's gate in front of RTPengine 26.3, PCMU
// flows both ways across a 488 and a 491 to re-INVITEs: both are rolled
// back, and no packet is lost or changed, but for the callee's packets
// sent while a re-INVITE was open: one that reaches the relay between the
// caller's sendonly offer and the rollback does not get to the caller.
func TestG2RollbackAudio(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengine263Image)
	gate := startGate(t, r, "claim-1")
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch})
	a, b := loopbackUDP(t), loopbackUDP(t)
	port := func(c *net.UDPConn) string { return strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port) }
	caller := strings.Replace(offer, "m=audio 40000", "m=audio "+port(a), 1)
	u := newUA(t, "callee", strings.Replace(answerSDP, "m=audio 50000", "m=audio "+port(b), 1))
	c := k.dial("rollback-audio", caller, u)
	fromA, fromB := relayAt(t, c.answer), relayAt(t, string(u.next(t, "INVITE")))
	if !twoWay(a, b, fromA, fromB) {
		t.Fatal("no media both ways through the relay after the call's setup")
	}

	ctx, stop := context.WithCancel(t.Context())
	ab, ba := &rtpLeg{name: "caller to callee"}, &rtpLeg{name: "callee to caller"}
	var wg sync.WaitGroup
	wg.Go(func() { ab.run(ctx, a, b, fromA, 1) })
	wg.Go(func() { ba.run(ctx, b, a, fromB, 2) })
	hold := strings.Replace(caller, "a=sendrecv", "a=sendonly", 1)
	var open [][2]time.Time // of each re-INVITE, to its final response
	for _, status := range []int{488, 491} {
		if !flowing(ab, ba) {
			t.Errorf("media stopped before the re-INVITE the callee rejects with %d", status)
		}
		u.re.Store(int32(status))
		start := time.Now()
		if _, m := c.send("INVITE", hold); m.Status != status {
			t.Errorf("re-INVITE: final response %d, want the callee's %d", m.Status, status)
		}
		open = append(open, [2]time.Time{start, time.Now()})
	}
	if !flowing(ab, ba) {
		t.Error("media stopped after the rollbacks")
	}
	stop()
	wg.Wait()
	if n := k.value("rbk1", 1); n != "2" {
		t.Errorf("rollbacks of set 1: %s, want 2", n)
	}
	skip := map[uint16]bool{}
	for _, p := range ba.sent {
		if slices.ContainsFunc(open, func(w [2]time.Time) bool { return !p.At.Before(w[0]) && p.At.Before(w[1]) }) {
			skip[p.Seq] = true
		}
	}
	ba.sent = slices.DeleteFunc(ba.sent, func(p rtp.Packet) bool { return skip[p.Seq] })
	ba.got = slices.DeleteFunc(ba.got, func(p rtp.Packet) bool { return skip[p.Seq] })
	ab.wantAll(t)
	ba.wantAll(t)
}
