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

package g0a

import (
	"strings"
	"testing"
)

func TestTcpdumpFrames(t *testing.T) {
	const ready = "pid 42\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"
	const counts = "1 packet captured\n1 packet received by filter\n0 packets dropped by kernel\n"
	for _, tc := range []struct {
		name, stderr, exit, wantErr string
	}{
		{"singular", ready + counts, "0\n", ""},
		{"CRLF", strings.ReplaceAll(ready+counts, "\n", "\r\n"), "0\r\n", ""},
		{"no interface drops", ready + counts + "0 packets dropped by interface\n", "0", ""},
		{"no listening line", "pid 42\n", "0", "no listening line"},
		{"never listening", counts, "0", "count before the listening line"},
		{"listening in an error", "could not start tcpdump: listening on br0\n" + counts, "0", "count before the listening line"},
		{"listening twice", ready + ready + counts, "0", "more than one listening line"},
		{"counts before listening", counts + ready, "0", "count before the listening line"},
		{"no kernel drops", ready + "1 packet captured\n1 packet received by filter\n", "0", "no kernel drop count"},
		{"kernel drops", ready + "1 packet captured\n2 packets received by filter\n1 packet dropped by kernel\n", "0", "kernel drop count is 1"},
		{"two kernel drop counts", ready + counts + "1 packet dropped by kernel\n", "0", `more than one tcpdump "dropped by kernel" count`},
		{"unreadable kernel drops", ready + counts + "? packets dropped by kernel\n", "0", "malformed"},
		{"unreadable interface drops", ready + counts + "? packets dropped by interface\n", "0", "malformed"},
		{"unreadable received count", ready + counts + "? packets received by filter\n", "0", "malformed"},
		{"interface drops", ready + counts + "1 packet dropped by interface\n", "0", "interface drop count is 1"},
		{"no captured count", ready + "1 packet received by filter\n0 packets dropped by kernel\n", "0", "no captured count"},
		{"two captured counts", ready + counts + "1 packet captured\n", "0", `more than one tcpdump "captured" count`},
		{"no received count", ready + "1 packet captured\n0 packets dropped by kernel\n", "0", "no received count"},
		// A G0a capture of 2026-12-05: one packet passed the filter but was
		// still unread when tcpdump stopped.
		{"received, not captured", "pid 880127\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n" +
			"4123 packets captured\n4124 packets received by filter\n0 packets dropped by kernel\n", "0\n", "captured 4123 of the 4124 packets"},
		{"count out of range", ready + strings.Repeat("9", 32) + " packets captured\n0 packets dropped by kernel\n", "0", "out of range"},
		{"tcpdump failed", ready + counts, "1\n", "exit"},
		{"exit status 01", ready + counts, "01\n", "exit"},
		{"no exit status", ready + counts, "", "exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "tcpdump.stderr", tc.stderr)
			writeFile(t, dir, "tcpdump.exit", tc.exit)
			frames, err := tcpdumpFrames(dir)
			if tc.wantErr == "" {
				if err != nil || frames != 1 {
					t.Errorf("got %d frames, %v; want 1", frames, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("got %d frames, %v; want an error with %q", frames, err, tc.wantErr)
			}
		})
	}
}
