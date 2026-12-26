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

package g2

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

func TestReadCapture(t *testing.T) {
	u := forgedPacket()
	one, two := tapPCAP(t, []capture.UDP{u}), tapPCAP(t, []capture.UDP{u, u})
	tail := two[:len(two)-1]
	// The second frame as a snaplen would cut it: its record holds 4
	// bytes less than the frame had.
	short := slices.Clone(two[:len(two)-4])
	frame := len(two) - len(one) - 16
	binary.LittleEndian.PutUint32(short[len(one)+8:], uint32(frame-4))
	counts := func(frames, kernel int) string {
		return fmt.Sprintf("tcpdump: listening on tap0, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"+
			"%d packets captured\n%d packets received by filter\n%d packets dropped by kernel\n", frames, frames+kernel, kernel)
	}
	for _, tc := range []struct {
		name         string
		pcap, stderr any
		read         int
		want         string // part of the error, "" for none
	}{
		{"whole", two, counts(2, 0), 2, ""},
		{"ends inside a record", tail, counts(2, 0), 1, "tap.pcap ends inside a record"},
		{"a frame cut short", short, counts(2, 0), 1, "tap.pcap has 1 frames cut short"},
		{"a frame less than captured", one, counts(2, 0), 1, "tcpdump captured 2 frames, tap.pcap holds 1"},
		{"dropped by the kernel", two, counts(2, 1), 2, "drop count is 1"},
		{"no counts", two, "", 2, "no listening line"},
		{"no stderr file", two, nil, 2, "tap.stderr"},
		{"no pcap", nil, counts(2, 0), 0, "tap.pcap"},
		{"an empty pcap", []byte{}, counts(0, 0), 0, "not a capture file"},
	} {
		files := map[string]any{}
		if b, ok := tc.pcap.([]byte); ok {
			files["tap.pcap"] = string(b)
		}
		if tc.stderr != nil {
			files["tap.stderr"] = tc.stderr
		}
		udps, err := ReadCapture(writeFiles(t, files), "tap.pcap", "tap.stderr", g0a.TcpdumpStats)
		if len(udps) != tc.read {
			t.Errorf("%s: read %d datagrams, want %d", tc.name, len(udps), tc.read)
		}
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: ReadCapture() = %v, want %q", tc.name, err, tc.want)
		}
	}
}
