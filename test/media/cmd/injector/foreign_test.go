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

package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// listen returns a loopback UDP socket for a UA's RTP port.
func listen(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestForeign(t *testing.T) {
	ua := listen(t)
	var out, errOut strings.Builder
	args := []string{"foreign", "-to", ua.LocalAddr().String(), "-duration", "400ms"}
	if code := run(context.Background(), args, &out, &errOut); code != 0 {
		t.Fatalf("exit status %d, stderr %q", code, errOut.String())
	}

	// 20 packets of 20 ms, one RTP stream of PCMU.
	var pcm []int16
	var ssrc, ts0 uint32
	var seq0 uint16
	buf := make([]byte, 2048)
	for i := range 20 {
		_ = ua.SetReadDeadline(time.Now().Add(time.Second))
		n, err := ua.Read(buf)
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		p := buf[:n]
		if n != 12+160 || p[0] != 0x80 || p[1]&0x7f != 0 {
			t.Fatalf("packet %d: %d bytes, header % x; want RTP v2 PCMU with 160 bytes", i, n, p[:min(n, 12)])
		}
		seq, ts := binary.BigEndian.Uint16(p[2:]), binary.BigEndian.Uint32(p[4:])
		if i == 0 {
			seq0, ts0, ssrc = seq, ts, binary.BigEndian.Uint32(p[8:])
			if p[1]&0x80 == 0 {
				t.Error("the first packet has no marker bit")
			}
		}
		if got := binary.BigEndian.Uint32(p[8:]); got != ssrc || seq != seq0+uint16(i) || ts != ts0+160*uint32(i) {
			t.Errorf("packet %d: SSRC %#x seq %d timestamp %d; want %#x, %d, %d", i, got, seq, ts, ssrc, seq0+uint16(i), ts0+160*uint32(i))
		}
		pcm = g711.Decode(pcm, p[12:])
	}
	// The injector's own tone, at full strength next to the others.
	x := make([]float64, len(pcm))
	peak := 0.0
	for i, s := range pcm {
		x[i] = float64(s)
		peak = max(peak, math.Abs(x[i]))
	}
	// The UAs' peak by default, within mu-law's step at that level.
	if peak < 0.95*g0a.ToneAmplitude || peak > 1.05*g0a.ToneAmplitude {
		t.Errorf("peak %v, want about %v", peak, g0a.ToneAmplitude)
	}
	own := tone.Magnitude(x, tone.Frequencies[3], 8000, tone.Rect)
	for _, f := range tone.Frequencies[:3] {
		if m := tone.Magnitude(x, f, 8000, tone.Rect); m*100 > own {
			t.Errorf("%v Hz at %g next to tone D at %g", f, m, own)
		}
	}

	// Each line is "sent SEQ TS UNIXNANO"; each send is 20 ms or more after
	// the one before, which a catch-up after a late send would break.
	var seqs, sends []int64
	sc := bufio.NewScanner(strings.NewReader(out.String()))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 || f[0] != "sent" {
			t.Fatalf("line %q, want sent SEQ TS UNIXNANO", sc.Text())
		}
		seq, _ := strconv.ParseInt(f[1], 10, 64)
		at, _ := strconv.ParseInt(f[3], 10, 64)
		seqs, sends = append(seqs, seq), append(sends, at)
	}
	if len(sends) != 20 {
		t.Fatalf("%d sends, want 20", len(sends))
	}
	var gaps []time.Duration
	for i := 1; i < len(sends); i++ {
		if seqs[i] != (seqs[i-1]+1)%65536 {
			t.Errorf("send %d: seq %d after %d", i, seqs[i], seqs[i-1])
		}
		gap := time.Duration(sends[i] - sends[i-1])
		if gap < 19*time.Millisecond {
			t.Errorf("send %d is %v after the one before, want at least 19 ms", i, gap)
		}
		gaps = append(gaps, gap)
	}
	slices.Sort(gaps)
	t.Logf("median gap %v", gaps[len(gaps)/2])
}

// -from binds the source address: on a host with several, as ua-2, the
// kernel would pick its main one.
func TestFrom(t *testing.T) {
	ua := listen(t)
	for _, args := range [][]string{{"foreign", "-duration", "20ms"}, {"mark", "-run", "r1", "-when", "before"}} {
		args = append(args, "-from", "127.0.0.2", "-to", ua.LocalAddr().String())
		var errOut strings.Builder
		if code := run(context.Background(), args, &strings.Builder{}, &errOut); code != 0 {
			t.Fatalf("%q: exit status %d, stderr %q", args, code, errOut.String())
		}
		_ = ua.SetReadDeadline(time.Now().Add(time.Second))
		_, src, err := ua.ReadFromUDPAddrPort(make([]byte, 2048))
		if err != nil || src.Addr() != netip.MustParseAddr("127.0.0.2") {
			t.Errorf("%q: from %v, %v; want 127.0.0.2", args, src, err)
		}
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"foreign"}, {"foreign", "-to", "x"}, {"foreign", "-to", "127.0.0.1:4000", "-duration", "10ms"},
		{"foreign", "-to", "127.0.0.1:4000", "extra"}, {"foreign", "-from", "x", "-to", "127.0.0.1:4000", "-duration", "20ms"},
		{"mark", "-from", "10.0.0.256", "-to", "127.0.0.1:9", "-run", "r1", "-when", "after"}} {
		if code := run(context.Background(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("injector %q: exit status %d, want 2", args, code)
		}
	}
}

// A port nothing listens on answers with an ICMP port unreachable, which
// stops a connected socket's next send but not an unconnected one's.
func TestForeignUnconnected(t *testing.T) {
	ua := listen(t)
	closed := ua.LocalAddr().String()
	_ = ua.Close()
	for _, unconnected := range []bool{false, true} {
		var out, errOut strings.Builder
		args := []string{"foreign", "-from", "127.0.0.1", "-to", closed, "-duration", "100ms"}
		if unconnected {
			args = append(args, "-unconnected")
		}
		code := run(context.Background(), args, &out, &errOut)
		sent := strings.Count(out.String(), "sent ")
		if unconnected && (code != 0 || sent != 5) || !unconnected && (code != 1 || !strings.Contains(errOut.String(), "connection refused")) {
			t.Errorf("unconnected %v: exit %d, %d sent, stderr %q", unconnected, code, sent, errOut.String())
		}
	}
}
