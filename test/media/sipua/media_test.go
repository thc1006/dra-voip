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

package sipua

import (
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// listen returns a UDP socket on a loopback port of its own.
func listen(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestMediaPausesStream(t *testing.T) {
	a, b := listen(t), listen(t)
	var out strings.Builder
	in := make(lines, 10)
	m := newMedia(a, playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: 10}, &out, in)
	peer := b.LocalAddr().(*net.UDPAddr)
	buf := make([]byte, 2048)
	next := func() rtp.Header {
		t.Helper()
		_ = b.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := b.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		h, _, err := rtp.Parse(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	var got []rtp.Header
	m.set(true, peer, 0)
	for i := range 6 {
		got = append(got, next())
		if i == 2 {
			m.set(true, peer, 0) // already sending there: goes on
		}
	}
	// Once the sender has stopped, its log counts the packets it sent.
	stopped := func(when string) {
		t.Helper()
		for len(got) < strings.Count(out.String(), "\n") {
			got = append(got, next())
		}
		_ = b.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, err := b.Read(buf); err == nil {
			t.Errorf("RTP after %s", when)
		}
	}
	m.set(false, nil, 0)
	stopped("the stop")
	restart := len(got)
	m.set(true, peer, 0)
	for range 2 {
		got = append(got, next())
	}
	// The peer's packets, the first and the last frame of the 10 s that the
	// recording may hold, are in it.
	const last = 10*8000 - 160
	frame := func(n int) []byte { return slices.Repeat([]byte{byte(0x10 + n)}, 160) }
	for i := range 2 {
		if _, err := b.WriteTo(inject.Packet(i == 0, uint16(i), uint32(last*i), 9, frame(i)), a.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		select {
		case <-in:
		case <-time.After(30 * time.Second):
			t.Fatal("the peer's packets not in rtp-in.tsv after 30 s")
		}
	}
	pcm, err := m.close()
	stopped("close")
	want := g711.Decode(nil, frame(0))
	want = g711.Decode(append(want, make([]int16, last-160)...), frame(1))
	if err != nil || !slices.Equal(pcm, want) {
		t.Errorf("close = %d samples, %v; want 10 s, silent between the two frames", len(pcm), err)
	}
	for i, h := range got {
		if h.SSRC != got[0].SSRC || h.Seq != got[0].Seq+uint16(i) || h.Timestamp != got[0].Timestamp+uint32(160*i) || h.Marker != (i == 0 || i == restart) {
			t.Errorf("packet %d: %+v; want packet %d of one stream, a marker on the first after each start", i, h, i)
		}
	}
}
