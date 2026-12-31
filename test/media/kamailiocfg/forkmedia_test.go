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
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// mediaSDP is an SDP whose audio goes to c.
func mediaSDP(c *net.UDPConn) string {
	a := c.LocalAddr().(*net.UDPAddr)
	return fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %[1]s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n"+
		"a=rtpmap:0 PCMU/8000\r\na=sendrecv\r\n", a.IP, a.Port)
}

var (
	sdpAddr = regexp.MustCompile(`(?m)^c=IN IP4 ([0-9.]+)\r$`)
	sdpPort = regexp.MustCompile(`(?m)^m=audio ([0-9]+) `)
)

// mediaAddr returns where the SDP of SIP message b sends audio.
func mediaAddr(t *testing.T, b []byte) *net.UDPAddr {
	t.Helper()
	m, err := sipmsg.Parse(b)
	a, p := sdpAddr.FindSubmatch(m.Body), sdpPort.FindSubmatch(m.Body)
	if err != nil || a == nil || p == nil {
		t.Fatalf("no audio address in (%v):\n%s", err, b)
	}
	addr, err := net.ResolveUDPAddr("udp4", string(a[1])+":"+string(p[1]))
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// pcmuPacket is an RTP packet of PCMU whose payload is mark.
func pcmuPacket(mark byte) []byte {
	return append([]byte{0x80, 0, 0, 1, 0, 0, 0, 160, 0, 0, 0, mark}, bytes.Repeat([]byte{mark}, 160)...)
}

// flows sends from's packets marked mark to the relay at to until c gets
// one, and fails if c gets one marked otherwise first.
func flows(t *testing.T, from *net.UDPConn, to *net.UDPAddr, c *net.UDPConn, mark byte) {
	t.Helper()
	buf := make([]byte, 2048)
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); {
		if _, err := from.WriteToUDP(pcmuPacket(mark), to); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		if n != 172 || buf[n-1] != mark {
			t.Fatalf("%s got a packet of %d bytes marked %q, want one marked %q", c.LocalAddr(), n, buf[n-1], mark)
		}
		return
	}
	t.Fatalf("%s got no packet from %s through %s", c.LocalAddr(), from.LocalAddr(), to)
}

// localPorts returns how many local ports r's answer to a query of call
// has on the side of each Via branch.
func (r *rtpengine) localPorts(t *testing.T, call string) map[string]int {
	t.Helper()
	c, err := net.Dial("udp4", netip.AddrPortFrom(r.IP, r.NGPort).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	// RTPengine answers a cookie it has seen from its cache.
	if _, err := fmt.Fprintf(c, "%d d7:call-id%d:%s7:command5:querye", time.Now().UnixNano(), len(call), call); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 65535)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(buf)
	_, reply, _ := bytes.Cut(buf[:n], []byte(" "))
	v, _, derr := offline.DecodeBencode(reply, 0)
	if err := errors.Join(err, derr); err != nil {
		t.Fatalf("query of %s: %v\n%s", call, err, reply)
	}
	ports := map[string]int{}
	d, _ := v.(map[string]any)
	tags, _ := d["tags"].(map[string]any)
	for _, tag := range tags {
		side, _ := tag.(map[string]any)
		branch, _ := side["via-branch"].(string)
		medias, _ := side["medias"].([]any)
		for _, m := range medias {
			media, _ := m.(map[string]any)
			streams, _ := media["streams"].([]any)
			for _, s := range streams {
				stream, _ := s.(map[string]any)
				if _, ok := stream["local port"]; ok {
					ports[branch]++
				}
			}
		}
	}
	return ports
}

// Through a real RTPengine: once the second branch answers, the relay
// deletes the first's callee side, so its ports go after RTPengine's
// delete delay, from a query's answer too, while media flows both ways on
// the answering branch only.
func TestG2ForkMedia(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	k := startCfg(t, forkCfg, uaList, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	first, second := newRawUA(t), newRawUA(t)
	first.tag, second.tag = "first", "second"
	media := map[string]*net.UDPConn{}
	for _, name := range []string{"caller", "first", "second"} {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		media[name] = c
	}
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "fork-media", "callee@"+first.addr, mediaSDP(media["caller"])))
	ring, inv := first.next(t, "INVITE "), second.next(t, "INVITE ")
	first.reply(ring, "180 Ringing", "")
	second.reply(inv, "200 OK", mediaSDP(media["second"]))
	resp := caller.next(t, "SIP/2.0 200")
	branch, answered := topVia.FindSubmatch(ring.b), topVia.FindSubmatch(inv.b)
	if branch == nil || answered == nil {
		t.Fatalf("no Via branch in\n%s\nor\n%s", ring.b, inv.b)
	}
	want := "deletion of call branch '' (via-branch '" + string(branch[1]) + "')"
	if !eventually(func() bool { return r.commands(t, "delete") == 1 && strings.Contains(r.settledLog(t), want) }) {
		t.Fatalf("RTPengine got %d deletes and did not log %q", r.commands(t, "delete"), want)
	}
	if p := r.localPorts(t, "fork-media"); p[string(branch[1])] != 2 || p[string(answered[1])] != 2 {
		t.Errorf("local ports by branch before the delete delay ended: %v, want 2 each", p)
	}
	// The first branch's packets go nowhere; the caller then gets the second's.
	if _, err := media["first"].WriteToUDP(pcmuPacket('f'), mediaAddr(t, ring.b)); err != nil {
		t.Fatal(err)
	}
	flows(t, media["second"], mediaAddr(t, inv.b), media["caller"], 's')
	flows(t, media["caller"], mediaAddr(t, resp), media["second"], 'c')
	// A deadline already past would fail the read before it took a packet.
	_ = media["first"].SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if n, _, err := media["first"].ReadFromUDP(make([]byte, 2048)); err == nil {
		t.Errorf("the first branch's UA got a packet of %d bytes", n)
	}
	// Each side has an RTP and an RTCP port; the first branch's go.
	before := r.sockets(t)
	for end := time.Now().Add(40 * time.Second); r.sockets(t) != before-2; time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		if time.Now().After(end) {
			t.Fatalf("%d media sockets 40 s after the branch delete, want %d", r.sockets(t), before-2)
		}
	}
	if p := r.localPorts(t, "fork-media"); p[string(branch[1])] != 0 || p[string(answered[1])] != 2 {
		t.Errorf("local ports by branch after the delete delay: %v, want none of %s and 2 of %s", p, branch[1], answered[1])
	}
	flows(t, media["caller"], mediaAddr(t, resp), media["second"], 'c')
	endForkCall(t, k, caller, second, "fork-media", resp)
	if !eventually(func() bool { return r.commands(t, "delete") == 2 }) {
		t.Errorf("RTPengine got %d deletes, want the branch's and the call's", r.commands(t, "delete"))
	}
}
