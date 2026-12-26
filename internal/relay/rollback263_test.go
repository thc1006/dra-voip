//go:build rtpengine263 && linux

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
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// startRTPengine263 runs RTPengine mr26.3.1.8 with a relay's argv, on a
// loopback address of its own, and returns a gate on its TCP NG listener,
// its address and media ports, and a function that removes the container.
func startRTPengine263(t *testing.T) (*epochGate, topology.Relay, func()) {
	t.Helper()
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	r := topology.Relay{Host: topology.Host{IP: netip.AddrFrom4([4]byte{127, 78, byte(rand.IntN(256)), byte(1 + rand.IntN(254))})},
		MediaMin: 20000, MediaMax: 20255}
	ip := r.IP.String()
	e := files.Endpoint{LocalIP: ip, AdvertisedIP: ip, MediaFirst: int64(r.MediaMin), MediaLast: int64(r.MediaMax),
		RelayBackend: files.EndpointListener{Transport: "TCP", BindIP: "127.0.0.1", Port: int64(port)}}
	name := fmt.Sprintf("%srelay-rtpengine263-%d-%d", containers.Prefix, os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { containertest.Remove(t, rt, name) })
	err = rt.Start(t.Context(), containers.Spec{Name: name, Image: g0a.RTPengine263Image, HostNetwork: true,
		Labels: map[string]string{"io.dravoip.tool": "relay-test"}, Args: append([]string{"rtpengine"}, rtpengineArgs(e)...)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := dialBackend(t.Context(), e.RelayBackend.Port, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return testEpochGate(t, conn), r, func() { containertest.RemoveEarly(t, rt, name) }
}

// sentTo returns the port RTPengine sends the first stream of tag's first
// media of call to, as its query says.
func sentTo(g *epochGate, call, tag string) any {
	g.mu.Lock()
	v, _ := g.ask(dict{{"command", "query"}, {"call-id", call}, {"from-tag", tag}})
	g.mu.Unlock()
	for _, k := range []any{"tags", tag, "medias", 0, "streams", 0, "endpoint", "port"} {
		if i, ok := k.(int); ok {
			l, _ := v.([]any)
			v = nil
			if i < len(l) {
				v = l[i]
			}
			continue
		}
		d, _ := v.(dict)
		v = get(d, k.(string))
	}
	return v
}

// On RTPengine mr26.3.1.8, a rollback through the gate after a re-offer
// with track-state puts the call back on its last exchange, and a second
// finds nothing; without track-state there is nothing to roll back.
func TestEpochGateRollbackRTPengine263(t *testing.T) {
	eg, _, _ := startRTPengine263(t)
	g, k := udp(t), udp(t)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	n := 0
	send := func(d dict, want string) {
		t.Helper()
		n++
		d = append(d, entry{"dra-proto", "2"}, entry{"dra-claim-uid", claimUID}, entry{"dra-relay-epoch", testEpoch}, entry{"dra-request-id", fmt.Sprint("r", n)})
		if reply := ask(t, k, g, string(encodeNG("k1", d))); !strings.Contains(reply, want) {
			t.Errorf("request %d, %v: reply %q, want %q", n, d[0].val, reply, want)
		}
	}
	sdp := func(port int) string {
		return fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", port)
	}
	const ok, nothing = "6:result2:ok", "d6:result5:error12:error-reason19:nothing rolled backe"
	for _, c := range []struct {
		call   string
		flags  []any
		rolled string
		port   int64
	}{
		{"c1", []any{"track-state"}, "d6:result2:oke", 40000},
		{"c2", []any{}, nothing, 40020},
	} {
		send(dict{{"command", "offer"}, {"call-id", c.call}, {"from-tag", "f1"}, {"sdp", sdp(40000)}}, ok)
		send(dict{{"command", "answer"}, {"call-id", c.call}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"sdp", sdp(40010)}}, ok)
		send(dict{{"command", "offer"}, {"call-id", c.call}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"sdp", sdp(40020)}, {"flags", c.flags}}, ok)
		rollback := dict{{"command", "query"}, {"call-id", rollbackPrefix + c.call}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"dra-op", "rollback"}}
		send(rollback, c.rolled)
		send(rollback, nothing)
		if port := sentTo(eg, c.call, "f1"); port != c.port {
			t.Errorf("%s: RTPengine sends f1's media to port %v, want %d", c.call, port, c.port)
		}
	}
}

// When RTPengine is gone, as after its process or container restarted, the
// gate ends on the rollback and Kamailio hears nothing, which g2.cfg counts
// as unknown, with no restore.
func TestEpochGateRollbackRTPengineGone(t *testing.T) {
	eg, _, stop := startRTPengine263(t)
	g, k := udp(t), udp(t)
	done := make(chan error, 1)
	go func() { done <- serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	sdp := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 40000 RTP/AVP 0\r\n"
	for i, d := range []dict{
		{{"command", "offer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"sdp", sdp}},
		{{"command", "answer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"sdp", sdp}},
		{{"command", "offer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"sdp", sdp}, {"flags", []any{"track-state"}}},
	} {
		d = append(d, entry{"dra-proto", "2"}, entry{"dra-claim-uid", claimUID}, entry{"dra-relay-epoch", testEpoch}, entry{"dra-request-id", fmt.Sprint("o", i)})
		if reply := ask(t, k, g, string(encodeNG("k1", d))); !strings.Contains(reply, "6:result2:ok") {
			t.Fatalf("%v: reply %q", d[0].val, reply)
		}
	}
	stop()
	if _, err := k.WriteTo(encodeNG("k2", testRollback), g.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, done); err == nil {
		t.Error("the gate went on without RTPengine")
	}
	if err := k.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	if n, err := k.Read(buf); err == nil {
		t.Errorf("Kamailio got %q, want no reply", buf[:n])
	}
}

// A rejected re-offer that changes only the direction, the one change that
// reaches the relay, leaves RTPengine no sockets once rolled back: 70 of
// them keep the call's count.
func TestEpochGateRollbackKeepsNoPorts(t *testing.T) {
	eg, r, _ := startRTPengine263(t)
	g, k := udp(t), udp(t)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	sdp := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 40000 RTP/AVP 0\r\n"
	n := 0
	send := func(d dict, want string) {
		t.Helper()
		n++
		d = append(d, entry{"dra-proto", "2"}, entry{"dra-claim-uid", claimUID}, entry{"dra-relay-epoch", testEpoch}, entry{"dra-request-id", fmt.Sprint("r", n)})
		if reply := ask(t, k, g, string(encodeNG("k1", d))); !strings.Contains(reply, want) {
			t.Fatalf("request %d, %v: reply %q, want %q", n, d[0].val, reply, want)
		}
	}
	send(dict{{"command", "offer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"sdp", sdp}}, "6:result2:ok")
	send(dict{{"command", "answer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"sdp", sdp}}, "6:result2:ok")
	before, err := g0a.MediaSockets(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	hold := sdp + "a=sendonly\r\n"
	for range 70 {
		send(dict{{"command", "offer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"sdp", hold}, {"flags", []any{"track-state"}}}, "6:result2:ok")
		send(dict{{"command", "query"}, {"call-id", rollbackPrefix + "c1"}, {"from-tag", "f1"}, {"to-tag", "t1"}, {"dra-op", "rollback"}}, "d6:result2:oke")
	}
	if after, err := g0a.MediaSockets(t.Context(), r); after != before || err != nil {
		t.Errorf("%d media sockets after 70 rolled back re-offers (%v), want the call's %d", after, err, before)
	}
}
