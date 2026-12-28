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
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket/layers"
)

func TestReadFrames(t *testing.T) {
	base := time.Date(2026, 12, 4, 14, 30, 0, 123456000, time.UTC) // pcap keeps microseconds
	pkts := packets(t, layers.LinkTypeEthernet, base)[:2]
	copy(pkts[0].data, "\xff\xff\xff\xff\xff\xff\x52\x54\x00\x4d\x00\x0b")
	copy(pkts[1].data, "\x52\x54\x00\x4d\x00\x0c\x52\x54\x00\x4d\x00\x0a")
	path := writePcap(t, layers.LinkTypeEthernet, 65535, pkts)
	got, err := ReadFrames(path)
	if err != nil || len(got) != 2 {
		t.Fatalf("ReadFrames() = %v, %v; want 2 frames", got, err)
	}
	for i, want := range []string{"ff:ff:ff:ff:ff:ff 52:54:00:4d:00:0b", "52:54:00:4d:00:0c 52:54:00:4d:00:0a"} {
		if got[i].Dst.String()+" "+got[i].Src.String() != want || !got[i].At.Equal(pkts[i].ci.Timestamp) {
			t.Errorf("frame %d: %v, want %s at %v", i, got[i], want, pkts[i].ci.Timestamp)
		}
	}
	if got, err := ReadFrames(writePcap(t, layers.LinkTypeEthernet, 65535, nil)); err != nil || len(got) != 0 {
		t.Errorf("no records: ReadFrames() = %v, %v; want none", got, err)
	}

	whole, _ := os.ReadFile(path)
	second := pcapHeaderLen + 16 + len(pkts[0].data) // where its record starts
	pkts[0].data, pkts[0].ci.CaptureLength = pkts[0].data[:13], 13
	for name, tc := range map[string]struct{ path, want string }{
		"no file":             {path + ".gone", "no such file"},
		"empty":               {save(t, "empty", nil), "EOF"},
		"cooked":              {writePcap(t, layers.LinkTypeLinuxSLL, 65535, nil), "not Ethernet"},
		"cut in the data":     {save(t, "data", whole[:len(whole)-1]), "frame 2"},
		"cut before the data": {save(t, "header", whole[:second+16]), "frame 2"},
		"cut in the header":   {save(t, "record", whole[:second+5]), "frame 2"},
		"short frame":         {writePcap(t, layers.LinkTypeEthernet, 13, pkts[:1]), "inside its Ethernet header"},
	} {
		if got, err := ReadFrames(tc.path); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: ReadFrames() = %v, %v; want an error with %q", name, got, err, tc.want)
		}
	}
}
