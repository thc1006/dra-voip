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
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
)

// pcapBytes is a pcap file of pkts and the offset where each record ends.
func pcapBytes(t *testing.T, pkts []pkt) ([]byte, []int64) {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	var ends []int64
	for _, p := range pkts {
		if err := w.WritePacket(p.ci, p.data); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, int64(b.Len()))
	}
	return b.Bytes(), ends
}

func payloads(udps []UDP) [][]byte {
	var out [][]byte
	for _, u := range udps {
		out = append(out, u.Payload)
	}
	return out
}

func TestReadUDPFromStart(t *testing.T) {
	path := writePcap(t, layers.LinkTypeEthernet, 65535, call(t))
	want, wantSt, err := ReadUDP(path)
	if err != nil {
		t.Fatal(err)
	}
	got, st, next, err := ReadUDPFrom(path, 0)
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(st, wantSt) {
		t.Errorf("ReadUDPFrom(0) = %d datagrams, %+v, %v; ReadUDP: %d, %+v", len(got), st, err, len(want), wantSt)
	}
	if fi, _ := os.Stat(path); next != fi.Size() {
		t.Errorf("next = %d, want the file size %d", next, fi.Size())
	}
}

func TestReadUDPFromNext(t *testing.T) {
	pkts := call(t)[:6] // 5 UDP and an ARP
	b, ends := pcapBytes(t, pkts)
	path := save(t, "cap.pcap", b[:ends[3]])
	first, _, next, err := ReadUDPFrom(path, 0)
	if err != nil || len(first) != 3 || next != ends[3] {
		t.Fatalf("first read: %d datagrams, next %d, %v", len(first), next, err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	rest, st, next, err := ReadUDPFrom(path, next)
	if err != nil || next != ends[5] || st.Frames != 2 || st.LinkType != "Ethernet" {
		t.Fatalf("second read: %+v, next %d, %v", st, next, err)
	}
	all, _, _ := ReadUDP(path)
	if !reflect.DeepEqual(payloads(rest), payloads(all[3:])) {
		t.Errorf("second read %q, want %q", payloads(rest), payloads(all[3:]))
	}
}

func TestReadUDPFromPartial(t *testing.T) {
	b, ends := pcapBytes(t, call(t))
	last := len(ends) - 1
	for _, cut := range []int64{ends[last-1] + 7, ends[last] - 1} { // inside the record header, then its data
		path := save(t, "cap.pcap", b[:cut])
		got, st, next, err := ReadUDPFrom(path, 0)
		if err != nil || len(got) != 12 || !st.IncompleteTail || next != ends[last-1] {
			t.Fatalf("cut at %d: %d datagrams, %+v, next %d, %v", cut, len(got), st, next, err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		got, st, next, err = ReadUDPFrom(path, next)
		if err != nil || len(got) != 1 || st.IncompleteTail || next != ends[last] {
			t.Errorf("after the rest: %d datagrams, %+v, next %d, %v", len(got), st, next, err)
		}
	}
}

func TestReadUDPFromNoDataYet(t *testing.T) {
	b, _ := pcapBytes(t, nil)
	for _, n := range []int{0, 3, 23} {
		if _, _, next, err := ReadUDPFrom(save(t, "cap.pcap", b[:n]), 0); !errors.Is(err, ErrNoDataYet) || next != 0 {
			t.Errorf("%d bytes: next %d, %v; want ErrNoDataYet", n, next, err)
		}
	}
	got, st, next, err := ReadUDPFrom(save(t, "cap.pcap", b), 0)
	if err != nil || len(got) != 0 || next != 24 || st.LinkType != "Ethernet" {
		t.Errorf("header only: %d datagrams, %+v, next %d, %v", len(got), st, next, err)
	}
}

func TestReadUDPFromPcapng(t *testing.T) {
	path := writePcapng(t, layers.LinkTypeEthernet, packets(t, layers.LinkTypeEthernet, time.Unix(1, 0)))
	if _, _, _, err := ReadUDPFrom(path, 0); err == nil || errors.Is(err, ErrNoDataYet) {
		t.Errorf("pcapng: %v, want an error", err)
	}
}

func TestReadUDPFromBadOffset(t *testing.T) {
	b, ends := pcapBytes(t, call(t))
	path := save(t, "cap.pcap", b)
	for _, off := range []int64{-1, 1, 23, ends[len(ends)-1] + 1} {
		if _, _, _, err := ReadUDPFrom(path, off); err == nil || errors.Is(err, ErrNoDataYet) {
			t.Errorf("offset %d: %v, want an error", off, err)
		}
	}
}

func TestFollowerFragmentsAcrossReads(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	b, ends := pcapBytes(t, fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, base))
	whole, _, err := ReadUDP(save(t, "whole.pcap", b))
	if err != nil || len(whole) != 1 {
		t.Fatalf("whole file: %d datagrams, %v", len(whole), err)
	}
	// The file grows by two fragments, then by the rest.
	path := save(t, "cap.pcap", b[:ends[1]])
	// ReadUDPFrom keeps nothing between calls: the two count as dropped.
	if _, st, _, err := ReadUDPFrom(path, 0); err != nil || st.FragmentsDropped != 2 {
		t.Errorf("ReadUDPFrom: %+v, %v; want 2 fragments dropped", st, err)
	}
	f := NewFollower(path)
	first, st, err := f.Read()
	// The two wait for the rest: held, not dropped.
	if err != nil || len(first) != 0 || st.Fragments != 2 || st.FragmentsDropped != 0 {
		t.Fatalf("first read: %d datagrams, %+v, %v; want 2 fragments held", len(first), st, err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	second, st, err := f.Read()
	if err != nil || !reflect.DeepEqual(second, whole) || st.Reassembled != 1 || f.Offset() != ends[len(ends)-1] {
		t.Errorf("second read: %d datagrams, %+v, offset %d, %v; want the whole file's one datagram", len(second), st, f.Offset(), err)
	}
	if third, _, err := f.Read(); err != nil || len(third) != 0 {
		t.Errorf("third read: %d datagrams, %v; want none", len(third), err)
	}
}

func TestFollowerGivesUp(t *testing.T) {
	// The rest of the datagram comes 31 s after its first fragment, too
	// late: the first two are given up, the rest wait for theirs.
	base := time.Unix(1764806400, 0).UTC()
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, base)
	for i := 2; i < len(pkts); i++ {
		pkts[i].ci.Timestamp = pkts[i].ci.Timestamp.Add(31 * time.Second)
	}
	b, ends := pcapBytes(t, pkts)
	path := save(t, "cap.pcap", b[:ends[1]])
	f := NewFollower(path)
	if _, st, err := f.Read(); err != nil || st.FragmentsDropped != 0 {
		t.Fatalf("first read: %+v, %v", st, err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, st, err := f.Read()
	if err != nil || len(got) != 0 || st.FragmentsDropped != 2 {
		t.Errorf("second read: %d datagrams, %+v, %v; want the first two fragments dropped", len(got), st, err)
	}
	if _, st, err := f.Read(); err != nil || st.FragmentsDropped != 0 {
		t.Errorf("third read: %+v, %v; want nothing dropped again", st, err)
	}
}
