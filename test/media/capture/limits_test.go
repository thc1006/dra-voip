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
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket/layers"
)

// lower sets *v to n for the test.
func lower[T int | int64](t *testing.T, v *T, n T) {
	old := *v
	*v = n
	t.Cleanup(func() { *v = old })
}

func TestReadLimits(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	pkts := packets(t, layers.LinkTypeEthernet, base) // 3 UDP datagrams
	pcap := writePcap(t, layers.LinkTypeEthernet, 65535, pkts)
	ng := writePcapng(t, layers.LinkTypeEthernet, pkts)
	size := func(p string) int64 {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	read := map[string]func() error{
		"pcap":     func() error { _, _, err := ReadUDP(pcap); return err },
		"pcapng":   func() error { _, _, err := ReadUDP(ng); return err },
		"from":     func() error { _, _, _, err := ReadUDPFrom(pcap, 0); return err },
		"follower": func() error { _, _, err := NewFollower(pcap).Read(); return err },
	}
	files := map[string]string{"pcap": pcap, "pcapng": ng, "from": pcap, "follower": pcap}
	for name, f := range read {
		t.Run(name, func(t *testing.T) {
			n := size(files[name])
			lower(t, &maxCaptureBytes, n)
			lower(t, &maxDatagrams, 3)
			if err := f(); err != nil {
				t.Errorf("at the bounds: %v", err)
			}
			lower(t, &maxCaptureBytes, n-1)
			want := fmt.Sprintf("capture file is %d bytes, over the limit of %d", n, n-1)
			if err := f(); err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Errorf("one byte over: %v, want %q", err, want)
			}
			lower(t, &maxCaptureBytes, n)
			lower(t, &maxDatagrams, 2)
			if err := f(); err == nil || !strings.HasSuffix(err.Error(), "capture holds more than 2 UDP datagrams") {
				t.Errorf("one datagram over: %v", err)
			}
		})
	}
}

func TestReadLimitDefaults(t *testing.T) {
	if maxCaptureBytes != MaxCaptureBytes || maxDatagrams != MaxDatagrams {
		t.Errorf("bounds %d, %d; want the exported %d, %d", maxCaptureBytes, maxDatagrams, MaxCaptureBytes, MaxDatagrams)
	}
}
