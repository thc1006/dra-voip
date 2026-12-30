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

package ngstream

import (
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

var (
	gate = netip.MustParseAddrPort("127.0.0.1:40000")
	rtp  = netip.MustParseAddrPort("127.0.0.1:2223")
	base = time.Unix(1764806400, 0).UTC()
)

// epoch starts the gate's cookies, as GateCookie wants them.
const epoch = "4f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"

var (
	ping  = epoch + "-1 d7:command4:pinge"
	offer = epoch + "-2 d7:command5:offer7:call-id2:c1e"
)

// seg is a segment from the gate at millisecond ms.
func seg(ms int, seq uint32, payload string) capture.TCP {
	return capture.TCP{At: base.Add(time.Duration(ms) * time.Millisecond), Src: gate, Dst: rtp, Seq: seq, ACK: true, Payload: []byte(payload)}
}

// flags returns s with SYN, FIN or RST set as named.
func flags(s capture.TCP, names ...string) capture.TCP {
	s.SYN, s.FIN, s.RST = slices.Contains(names, "SYN"), slices.Contains(names, "FIN"), slices.Contains(names, "RST")
	return s
}

// cookies returns the number of each message's cookie and its time.
func cookies(d Direction) []string {
	var out []string
	for _, m := range d.Messages {
		out = append(out, strings.TrimPrefix(m.Cookie, epoch)+"@"+m.At.Sub(base).String())
	}
	return out
}

func TestSplit(t *testing.T) {
	syn := flags(seg(0, 99, ""), "SYN")
	n := uint32(len(ping))
	for _, tc := range []struct {
		name         string
		segs         []capture.TCP
		want         []string
		skipped, cut int
	}{
		{"two in a segment", []capture.TCP{syn, seg(1, 100, ping+offer)}, []string{"-1@1ms", "-2@1ms"}, 0, 0},
		{"one across two", []capture.TCP{syn, seg(1, 100, offer[:10]), seg(2, 110, offer[10:])}, []string{"-2@2ms"}, 0, 0},
		{"retransmitted", []capture.TCP{syn, seg(1, 100, ping), seg(2, 100, ping), seg(3, 100+n, offer)}, []string{"-1@1ms", "-2@3ms"}, 0, 0},
		{"reset inside a message", []capture.TCP{syn, seg(1, 100, ping+offer[:10]), flags(seg(2, 110+n, ""), "RST"), seg(3, 110+n, offer[10:])},
			[]string{"-1@1ms"}, 0, 10},
		{"bytes after a FIN", []capture.TCP{syn, flags(seg(1, 100, ping), "FIN"), seg(2, 101+n, offer)}, []string{"-1@1ms"}, 0, 0},
		{"SYN, then no message", []capture.TCP{syn, seg(1, 100, "xx"), seg(2, 102, ping)}, []string{"-1@2ms"}, 0, 2},
		{"no message twice", []capture.TCP{syn, seg(1, 100, ping+"xx"), seg(2, 102+n, "y"), seg(3, 103+n, offer), seg(4, 103+n+uint32(len(offer)), "zz")}, []string{"-1@1ms", "-2@3ms"}, 0, 5},
		{"empty cookie", []capture.TCP{syn, seg(1, 100, " d7:command4:pinge")}, nil, 0, 18},
		{"cookie of another form", []capture.TCP{syn, seg(1, 100, "12345_6 d7:command4:pinge")}, nil, 0, 25},
		{"not a dictionary", []capture.TCP{syn, seg(1, 100, epoch+"-1 li1ee")}, nil, 0, len(epoch) + 8},
		// The capture started on the open connection, inside a message.
		{"no SYN", []capture.TCP{seg(1, 3000000017, "4:pinge"), seg(2, 3000000024, offer)}, []string{"-2@2ms"}, 7, 0},
		{"no SYN, tail without a colon", []capture.TCP{seg(1, 1000, "1e"), seg(2, 1002, ping)}, []string{"-1@2ms"}, 2, 0},
		{"sequence wraps", []capture.TCP{seg(1, 4294967290, ping), seg(2, 4294967290, ping), seg(3, 4294967290+n, offer)},
			[]string{"-1@1ms", "-2@3ms"}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds, err := Split(tc.segs, GateCookie)
			if err != nil || len(ds) != 1 {
				t.Fatalf("Split = %+v, %v; want one direction", ds, err)
			}
			d := ds[0]
			if got := cookies(d); !slices.Equal(got, tc.want) || d.Skipped != tc.skipped || d.Cut != tc.cut {
				t.Errorf("messages %q, skipped %d, cut %d; want %q, %d, %d", got, d.Skipped, d.Cut, tc.want, tc.skipped, tc.cut)
			}
		})
	}
}

func TestSplitValues(t *testing.T) {
	reply := capture.TCP{At: base.Add(2 * time.Millisecond), Src: rtp, Dst: gate, Seq: 500, ACK: true, Payload: []byte(epoch + "-2 d6:result2:oke")}
	ds, err := Split([]capture.TCP{seg(1, 100, offer), reply}, GateCookie)
	if err != nil || len(ds) != 2 {
		t.Fatalf("Split = %+v, %v; want two directions", ds, err)
	}
	if v := ds[0].Messages[0].Value; ds[0].Src != gate || v["command"] != "offer" || v["call-id"] != "c1" {
		t.Errorf("gate's message %v from %v", v, ds[0].Src)
	}
	if v := ds[1].Messages[0].Value; ds[1].Src != rtp || v["result"] != "ok" {
		t.Errorf("RTPengine's message %v from %v", v, ds[1].Src)
	}
}

// A SYN after a FIN or a reset is a new connection on the same ports.
func TestSplitReusedPorts(t *testing.T) {
	ds, err := Split([]capture.TCP{flags(seg(0, 99, ""), "SYN"), flags(seg(1, 100, ping), "FIN"),
		flags(seg(2, 7000, ""), "SYN"), seg(3, 7001, offer)}, GateCookie)
	if err != nil || len(ds) != 2 || !slices.Equal(cookies(ds[0]), []string{"-1@1ms"}) || !slices.Equal(cookies(ds[1]), []string{"-2@3ms"}) {
		t.Errorf("Split = %+v, %v; want ping, then a new direction with the offer", ds, err)
	}
}

// Bytes the capture missed, or a segment before an unsynced stream's
// start, leave the rest of the direction unknown.
func TestSplitErrors(t *testing.T) {
	n := uint32(len(ping))
	for _, tc := range []struct {
		name string
		segs []capture.TCP
		want string
		// msgs are the cookies of all directions.
		msgs []string
	}{
		{"gap", []capture.TCP{seg(1, 100, ping), seg(2, 100+n+8, offer)}, "8 bytes before sequence " + strconv.Itoa(int(100+n+8)), []string{"-1@1ms", "-2@2ms"}},
		{"gap, then the middle of a message", []capture.TCP{seg(1, 100, ping), seg(2, 200, offer[10:]), seg(3, 200+uint32(len(offer[10:])), offer)},
			"bytes before sequence 200", []string{"-1@1ms", "-2@3ms"}},
		{"half a message, then a gap", []capture.TCP{seg(1, 100, ping), seg(2, 100+n, offer[:10]), seg(3, 200, offer)},
			"bytes before sequence 200", []string{"-1@1ms", "-2@3ms"}},
		// The sender had no ACK for the ping and sends it again.
		{"gap, then bytes from before it", []capture.TCP{seg(1, 100, ping), seg(2, 100+n+8, offer), seg(3, 100, ping)},
			"8 bytes before sequence " + strconv.Itoa(int(100+n+8)), []string{"-1@1ms", "-2@2ms"}},
		// A dropped reply is missed bytes too, though no payload follows it.
		{"FIN past the bytes seen", []capture.TCP{seg(1, 100, ping), flags(seg(2, 100+n+28, ""), "FIN")}, "28 bytes before sequence " + strconv.Itoa(int(100+n+28)), []string{"-1@1ms"}},
		{"ACK past the bytes seen", []capture.TCP{seg(1, 100, ping), seg(2, 100+n+28, "")}, "28 bytes before sequence " + strconv.Itoa(int(100+n+28)), []string{"-1@1ms"}},
		{"before the start", []capture.TCP{seg(1, 200, ping), seg(2, 150, offer)}, "before the stream's start at 200", []string{"-1@1ms"}},
	} {
		ds, err := Split(tc.segs, GateCookie)
		if !errors.Is(err, errMissed) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Split = %v, want errMissed and %q", tc.name, err, tc.want)
		}
		var got []string
		for _, d := range ds {
			got = append(got, cookies(d)...)
		}
		if !slices.Equal(got, tc.msgs) {
			t.Errorf("%s: messages %q, want %q", tc.name, got, tc.msgs)
		}
	}
}
