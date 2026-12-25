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

package pcaptest

import (
	"bytes"
	"net/netip"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

func TestWriteUDP(t *testing.T) {
	at := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	want := []capture.UDP{
		{At: at, Src: netip.MustParseAddrPort("10.77.0.10:5060"), Dst: netip.MustParseAddrPort("10.77.0.11:2000"), Payload: []byte("first")},
		{At: at.Add(1500 * time.Microsecond), Src: netip.MustParseAddrPort("10.77.0.11:2000"), Dst: netip.MustParseAddrPort("10.77.0.10:5060"),
			Payload: []byte("second")},
	}
	file := filepath.Join(t.TempDir(), "a.pcap")
	WriteUDP(t, file, want)
	got, _, err := capture.ReadUDP(file)
	if err != nil || len(got) != len(want) {
		t.Fatalf("ReadUDP of WriteUDP's file: %d datagrams, %v; want %d", len(got), err, len(want))
	}
	for i, g := range got {
		w := want[i]
		if !g.At.Equal(w.At) || g.Src != w.Src || g.Dst != w.Dst || !bytes.Equal(g.Payload, w.Payload) {
			t.Errorf("datagram %d: got %v %v to %v %q, want %v %v to %v %q", i, g.At, g.Src, g.Dst, g.Payload, w.At, w.Src, w.Dst, w.Payload)
		}
	}
}

func TestWriteTCP(t *testing.T) {
	at := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	src, dst := netip.MustParseAddrPort("127.0.0.1:40000"), netip.MustParseAddrPort("127.0.0.1:26400")
	want := []capture.TCP{
		{At: at, Src: src, Dst: dst, Seq: 100, SYN: true, Payload: []byte{}},
		{At: at.Add(time.Millisecond), Src: src, Dst: dst, Seq: 101, Ack: 7, ACK: true, FIN: true, Payload: []byte("first")},
		{At: at.Add(2 * time.Millisecond), Src: dst, Dst: src, Seq: 7, RST: true, Payload: []byte{}},
	}
	file := filepath.Join(t.TempDir(), "a.pcap")
	WriteTCP(t, file, want)
	got, _, err := capture.ReadTCP(file)
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i].At, got[i].Payload = got[i].At.UTC(), append([]byte{}, got[i].Payload...)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadTCP of WriteTCP's file = %+v, want %+v", got, want)
	}
}
