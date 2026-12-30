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
	"context"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
)

// lines passes each write, one line of rtp-in.tsv, to the test.
type lines chan string

func (l lines) Write(b []byte) (int, error) {
	l <- string(b)
	return len(b), nil
}

func TestRecordReordered(t *testing.T) {
	rx, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rx.Close() }()
	log := make(lines, 10)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan []int16)
	go func() {
		pcm, err := record(ctx, rx, log, 5*160)
		if err != nil {
			t.Error(err)
		}
		done <- pcm
	}()
	frame := func(n int) []byte { return slices.Repeat([]byte{byte(0x10 + n)}, 160) }
	var ts uint32 = 4294967000 // wraps after the first frames
	// Frame 1 comes after frame 2, frame 3 never, frame 4 in PCMA; one packet is of another
	// SSRC, one is older than the first, one is past the five frames that the
	// recording may hold, one is a DTMF event in frame 3's place, and one is
	// not RTP.
	event := inject.Packet(false, 13, ts+480, 7, frame(3))
	event[1] = 101
	pcma := inject.Packet(false, 14, ts+640, 7, frame(4))
	pcma[1] = 8
	for _, p := range [][]byte{inject.Packet(true, 10, ts, 7, frame(0)), inject.Packet(false, 12, ts+320, 7, frame(2)),
		inject.Packet(false, 11, ts+160, 7, frame(1)), pcma,
		inject.Packet(false, 1, ts+160, 8, frame(9)), inject.Packet(false, 9, ts-160, 7, frame(9)),
		inject.Packet(false, 15, ts+800, 7, frame(9)), event, []byte("not rtp")} {
		if _, err := rx.WriteToUDP(p, rx.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for range 8 {
		select {
		case l := <-log:
			got = append(got, l)
		case <-time.After(30 * time.Second):
			t.Fatalf("rtp-in.tsv after 30 s:\n%s", strings.Join(got, ""))
		}
	}
	cancel()
	pcm := <-done
	var want []int16
	for n := range 3 {
		want = g711.Decode(want, frame(n))
	}
	want = append(want, make([]int16, 160)...)
	want = append(want, slices.Repeat([]int16{g711.DecodeALaw(frame(4)[0])}, 160)...)
	if !slices.Equal(pcm, want) {
		t.Errorf("recording of %d samples, want %d: frames 0, 1, 2, silence and 4", len(pcm), len(want))
	}
	if !strings.Contains(got[2], "\t7\t11\t"+"4294967160\t0\tfalse\t") || !strings.Contains(got[4], "\t8\t1\t") {
		t.Errorf("rtp-in.tsv, in arrival order:\n%s", strings.Join(got, ""))
	}
}
