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
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// rtpengine is the pinned RTPengine on the host network.
type rtpengine struct {
	topology.Relay
	rt   *containers.Runtime
	name string
}

// relays counts this binary's relays, whose addresses start at relayBase.
var (
	relayBase = rand.Uint32N(1 << 16)
	relays    atomic.Uint32
)

// startRTPengine starts RTPengine from image with the 256 media ports of a
// G0a relay, on a loopback address of its own so that other tests' sockets
// do not count, and waits until it answers a ping. It also listens for TCP
// NG, as for the gate, on the port after NGPort.
func startRTPengine(t *testing.T, image string) *rtpengine {
	t.Helper()
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	// A relay on a taken address does not start, and its test would talk to
	// the relay already there.
	n := relayBase + relays.Add(1)
	ip := netip.AddrFrom4([4]byte{127, 77, byte(n / 254), byte(1 + n%254)})
	r := &rtpengine{Relay: topology.Relay{Host: topology.Host{Name: "relay", IP: ip}, NGPort: 2223, MediaMin: 20000, MediaMax: 20255},
		rt: rt, name: fmt.Sprintf("%sg2cfg-rtpengine-%d-%d", containers.Prefix, os.Getpid(), time.Now().UnixNano())}
	t.Cleanup(func() { containertest.Remove(t, rt, r.name) })
	err = rt.Start(t.Context(), containers.Spec{Name: r.name, Image: image,
		Labels: map[string]string{"io.dravoip.tool": "g2cfg-test"}, HostNetwork: true,
		// No media flows: the calls must outlive the default timeout of 60 s.
		Args: append(g0a.RelayArgs(r.Relay), "--timeout=600", fmt.Sprintf("--listen-tcp-ng=%s:%d", ip, r.NGPort+1))})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("udp4", netip.AddrPortFrom(ip, r.NGPort).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	buf := make([]byte, 64)
	// The log of r has the ping, which a relay already there would answer too.
	ping := "Received command 'ping' from " + c.LocalAddr().String()
	if !eventually(func() bool {
		_, _ = c.Write([]byte("p d7:command4:pinge"))
		_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, err := c.Read(buf)
		return err == nil && string(buf[:n]) == "p d6:result4:ponge" && strings.Contains(r.log(t), ping)
	}) {
		log, _ := rt.Logs(context.Background(), r.name)
		t.Fatalf("RTPengine on %s does not answer a ping:\n%s", ip, log)
	}
	return r
}

// sockets returns how many UDP sockets are bound to r's media ports.
func (r *rtpengine) sockets(t *testing.T) int {
	t.Helper()
	n, err := g0a.MediaSockets(t.Context(), r.Relay)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// log returns what r has logged.
func (r *rtpengine) log(t *testing.T) string {
	t.Helper()
	log, err := r.rt.Logs(t.Context(), r.name)
	if err != nil {
		t.Fatal(err)
	}
	return string(log)
}

// commands returns how many requests with command cmd r has logged. It
// sends r a list command from a port of its own and reads the log until
// that command is in it, so that each command r answered before is
// counted. RTPengine answers a cookie it has seen from its cache and logs
// it only as a duplicate, so the cookie is new.
func (r *rtpengine) commands(t *testing.T, cmd string) int {
	t.Helper()
	c, err := net.Dial("udp4", netip.AddrPortFrom(r.IP, r.NGPort).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	list := "Received command 'list' from " + c.LocalAddr().String()
	req := fmt.Sprintf("%d d7:command4:liste", time.Now().UnixNano())
	var log string
	if !eventually(func() bool {
		_, _ = c.Write([]byte(req))
		log = r.log(t)
		return strings.Contains(log, list)
	}) {
		t.Fatalf("RTPengine logged no %q:\n%s", list, log)
	}
	return strings.Count(log, "Received command '"+cmd+"'")
}

// A re-INVITE the callee rejects leaves the relay with the sockets of the
// call's last exchange only, whatever the re-INVITE changed: on a relay
// of 256 ports, 70 rejections of each kind leave room for the offer of a
// new call. Kamailio refuses a new port or address, a codec change or a
// new m-line itself.
func TestG2RejectedReinviteKeepsNoPorts(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	k := startG2(t, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(488)
	const rejections = 70
	// The relay's log is read as it is, so the counts are kept here: a
	// count read right after a call's setup can miss the setup's lines.
	offers, answers := 0, 0
	for n, tc := range []struct {
		name     string
		sdp      func(i int) string
		restored bool
	}{
		{"direction", func(int) string { return hold }, true},
		{"hold0", func(int) string { return strings.Replace(hold, "c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0", 1) }, true},
		{"ports", func(i int) string {
			return strings.Replace(offer, "m=audio 40000", fmt.Sprintf("m=audio %d", 40002+2*i), 1)
		}, false},
		{"address", func(i int) string {
			return strings.Replace(offer, "c=IN IP4 127.0.0.1", fmt.Sprintf("c=IN IP4 127.0.%d.1", 1+i), 1)
		}, false},
		{"codec", func(int) string {
			return strings.Replace(offer, "RTP/AVP 0\r\na=rtpmap:0 PCMU", "RTP/AVP 8\r\na=rtpmap:8 PCMA", 1)
		}, false},
		{"m-line", func(int) string { return offer + "m=video 40010 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n" }, false},
	} {
		c := k.dial("ports-"+tc.name, offer, u)
		offers, answers = offers+1, answers+1
		// Each call holds an RTP and an RTCP socket for each side. One run
		// counted a fifth that closed on its own, so the counts wait.
		before := 4 * (n + 1)
		if !eventually(func() bool { return r.sockets(t) == before }) {
			t.Fatalf("%s: %d media sockets after the call's setup, want %d", tc.name, r.sockets(t), before)
		}
		for i := range rejections {
			if _, m := c.send("INVITE", tc.sdp(i)); m.Status != 488 {
				t.Fatalf("%s: re-INVITE %d: final response %d, want 488", tc.name, i+1, m.Status)
			}
		}
		if tc.restored {
			offers, answers = offers+2*rejections, answers+rejections
		}
		if !eventually(func() bool {
			return r.commands(t, "offer") == offers && r.commands(t, "answer") == answers
		}) {
			t.Fatalf("%s: the relay got %d offers and %d answers, want %d and %d", tc.name,
				r.commands(t, "offer"), r.commands(t, "answer"), offers, answers)
		}
		if !eventually(func() bool { return r.sockets(t) == before }) {
			t.Errorf("%s: %d rejected re-INVITEs left %d media sockets, want the %d of the call's last exchange",
				tc.name, rejections, r.sockets(t), before)
		}
	}
	if log := k.settledLog("G2-RESTORE", "G2-NO-RESTORE", "G2-PENDING"); log != "" {
		t.Errorf("restores did not all succeed:\n%s", log)
	}
	if _, m := k.inviteSDP("ports-after", "callee@"+u.addr, offer); m.Status != 200 {
		t.Errorf("INVITE after the rejections: final response %d, want 200", m.Status)
	}
}
