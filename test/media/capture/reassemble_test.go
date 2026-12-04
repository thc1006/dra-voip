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

package capture

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
)

// fragment splits the IPv4 packet ip, which has a 20-byte header, into
// fragments of at most mtu bytes with IP id id.
func fragment(ip []byte, mtu int, id uint16) [][]byte {
	data := ip[20:]
	step := (mtu - 20) &^ 7
	var out [][]byte
	for off := 0; off < len(data); off += step {
		end := min(off+step, len(data))
		f := append(slices.Clone(ip[:20]), data[off:end]...)
		binary.BigEndian.PutUint16(f[2:], uint16(len(f)))
		binary.BigEndian.PutUint16(f[4:], id)
		fo := uint16(off / 8)
		if end < len(data) {
			fo |= 0x2000 // MF
		}
		binary.BigEndian.PutUint16(f[6:], fo)
		out = append(out, f)
	}
	return out
}

// fragPkts frames the fragments of a UDP datagram carrying payload, 1 ms
// apart from base, padding short Ethernet frames to 60 bytes.
func fragPkts(t *testing.T, lt layers.LinkType, payload []byte, mtu int, base time.Time) []pkt {
	t.Helper()
	var out []pkt
	for i, f := range fragment(udp4(t, 25001, 5060, payload), mtu, 0x1234) {
		d := frame(lt, etherIPv4, f)
		if lt == layers.LinkTypeEthernet && len(d) < 60 {
			d = append(d, make([]byte, 60-len(d))...)
		}
		ci := gopacket.CaptureInfo{Timestamp: base.Add(time.Duration(i) * time.Millisecond), CaptureLength: len(d), Length: len(d)}
		out = append(out, pkt{ci, d})
	}
	return out
}

// bigReply is the size of RTPengine's reply to a delete in the G0a smoke
// call, which MTU 1500 splits into 5 fragments.
func bigReply() []byte {
	b := make([]byte, 7385)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

func readFrags(t *testing.T, pkts []pkt) ([]UDP, Stats) {
	t.Helper()
	got, st, err := ReadUDP(writePcap(t, layers.LinkTypeEthernet, 65535, pkts))
	if err != nil {
		t.Fatal(err)
	}
	return got, st
}

func TestReassembleFive(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, base)
	if len(pkts) != 5 {
		t.Fatalf("%d fragments, want 5", len(pkts))
	}
	got, st := readFrags(t, pkts)
	if len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) {
		t.Fatalf("got %d datagrams", len(got))
	}
	if !got[0].At.Equal(base.Add(4 * time.Millisecond)) {
		t.Errorf("At = %v, want the last fragment's time", got[0].At)
	}
	if got[0].Src.String() != "10.77.10.11:25001" || got[0].Dst.String() != "10.77.10.21:5060" {
		t.Errorf("%v to %v", got[0].Src, got[0].Dst)
	}
	if st.Fragments != 5 || st.Reassembled != 1 || st.FragmentsDropped != 0 || st.UDP != 1 {
		t.Errorf("stats %+v", st)
	}
}

func TestReassembleOutOfOrder(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, base)
	r := rand.New(rand.NewPCG(1, 2))
	r.Shuffle(len(pkts), func(i, j int) { pkts[i], pkts[j] = pkts[j], pkts[i] })
	got, st := readFrags(t, pkts)
	if len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) || !got[0].At.Equal(pkts[4].ci.Timestamp) {
		t.Fatalf("got %d datagrams", len(got))
	}
	if st.Fragments != 5 || st.Reassembled != 1 || st.FragmentsDropped != 0 {
		t.Errorf("stats %+v", st)
	}
}

func TestReassembleMissing(t *testing.T) {
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, time.Unix(1, 0))
	got, st := readFrags(t, slices.Delete(pkts, 2, 3))
	if len(got) != 0 || st.Fragments != 4 || st.FragmentsDropped != 4 || st.Reassembled != 0 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
}

func TestReassembleNoLast(t *testing.T) {
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, time.Unix(1, 0))
	got, st := readFrags(t, pkts[:4])
	if len(got) != 0 || st.Fragments != 4 || st.FragmentsDropped != 4 || st.Reassembled != 0 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
}
