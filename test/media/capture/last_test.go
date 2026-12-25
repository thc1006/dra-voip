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
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/gopacket/gopacket/layers"
)

func TestLastRecordTime(t *testing.T) {
	base := time.Date(2026, 12, 4, 14, 30, 0, 123456000, time.UTC) // pcap keeps microseconds
	pkts := packets(t, layers.LinkTypeEthernet, base)[:3]
	for name, path := range map[string]string{
		"pcap": writePcap(t, layers.LinkTypeEthernet, 0, pkts), "pcapng": writePcapng(t, layers.LinkTypeEthernet, pkts),
	} {
		at, ok, err := LastRecordTime(path)
		if want := pkts[2].ci.Timestamp; !at.Equal(want) || !ok || err != nil {
			t.Errorf("%s: LastRecordTime = %v, %v, %v; want %v", name, at, ok, err, want)
		}
		// The third record written in part, as a killed tcpdump leaves it.
		b, _ := os.ReadFile(path)
		cut := save(t, "cut."+name, b[:len(b)-10])
		at, ok, err = LastRecordTime(cut)
		if want := pkts[1].ci.Timestamp; !at.Equal(want) || !ok || err != nil {
			t.Errorf("%s cut: LastRecordTime = %v, %v, %v; want %v", name, at, ok, err, want)
		}
		if _, st, err := ReadUDP(cut); err != nil || !st.IncompleteTail {
			t.Errorf("%s cut: ReadUDP %+v, %v; want an incomplete tail", name, st, err)
		}
	}
	empty := writePcap(t, layers.LinkTypeEthernet, 0, nil)
	if at, ok, err := LastRecordTime(empty); ok || err != nil || !at.IsZero() {
		t.Errorf("no records: LastRecordTime = %v, %v, %v", at, ok, err)
	}
	if _, _, err := LastRecordTime(save(t, "junk", []byte("junk at all"))); err == nil {
		t.Error("LastRecordTime took a file that is not a capture")
	}
}

func TestStatsLost(t *testing.T) {
	for want, s := range map[string]Stats{
		"<nil>":                            {Frames: 3, UDP: 2, SkippedNonUDP: 1, Fragments: 2, Reassembled: 1},
		"ends inside a record":             {IncompleteTail: true},
		"has 2 frames cut short":           {Truncated: 2},
		"has 1 fragments not put together": {FragmentsDropped: 1},
	} {
		if got := fmt.Sprint(s.Lost()); got != want {
			t.Errorf("%+v: Lost() = %s, want %s", s, got, want)
		}
	}
}
