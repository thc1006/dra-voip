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

package nat_test

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/nat"
)

// eventsErr checks the conntrack events that ctevents wrote to the
// router's log in the run in dir: it listened, lost none and did not
// fail, and saw one mapping made of ua-a's RTP and none ended during the
// run.
func eventsErr(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "logs/dravoip-g0a-nat.log"))
	if err != nil {
		return err
	}
	if !strings.Contains(string(b), "listening\n") || strings.Contains(string(b), "lost events") {
		return fmt.Errorf("the router's log does not hold every conntrack event:\n%s", b)
	}
	rtp := netip.MustParseAddrPort("10.77.11.21:4000")
	n := map[string]int{}
	for l := range strings.Lines(string(b)) {
		if strings.HasPrefix(l, "ctevents:") {
			return fmt.Errorf("ctevents failed: %s", strings.TrimSpace(l))
		}
		ms, err := nat.ParseConntrack(l)
		if err != nil {
			return err
		}
		if len(ms) == 1 && ms[0].Inner == rtp {
			_, event, _ := strings.Cut(l, " event=")
			event, _, _ = strings.Cut(event, " ")
			n[event]++
		}
	}
	if n["NEW"] != 1 || n["DESTROY"] != 0 {
		return fmt.Errorf("%d NEW and %d DESTROY events of %v, want 1 and 0", n["NEW"], n["DESTROY"], rtp)
	}
	return nil
}

func TestEventsErr(t *testing.T) {
	const ev = "ipv4 2 udp 17 30 src=10.77.11.21 dst=10.77.10.11 sport=4000 dport=20114 src=10.77.10.11 dst=10.77.10.21 sport=20114 dport=40035 event=%s id=7 at=2026-12-16T09:00:00Z\n"
	sip := "ipv4 2 udp 17 30 src=10.77.11.21 dst=10.77.10.5 sport=5060 dport=5060 src=10.77.10.5 dst=10.77.10.21 sport=5060 dport=40001 event=NEW id=6 at=2026-12-16T09:00:00Z\n"
	newRTP, destroyRTP := fmt.Sprintf(ev, "NEW"), fmt.Sprintf(ev, "DESTROY")
	for _, tc := range []struct {
		name, log, want string
	}{
		{"one mapping", "listening\n" + sip + newRTP, ""},
		{"not listening", sip + newRTP, "does not hold every conntrack event"},
		{"lost", "listening\n" + newRTP + "lost events: the socket buffer was full\n", "does not hold every conntrack event"},
		{"made again", "listening\n" + newRTP + destroyRTP + newRTP, "2 NEW and 1 DESTROY events of 10.77.11.21:4000"},
		{"ended", "listening\n" + newRTP + destroyRTP, "1 NEW and 1 DESTROY events of 10.77.11.21:4000"},
		{"failed", "listening\n" + newRTP + "ctevents: recvfrom: bad file descriptor\n", "ctevents failed: ctevents: recvfrom"},
		{"none", "listening\n" + sip, "0 NEW and 0 DESTROY events"},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "logs/dravoip-g0a-nat.log"), []byte(tc.log), 0o644); err != nil {
			t.Fatal(err)
		}
		err := eventsErr(dir)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if err := eventsErr(t.TempDir()); err == nil {
		t.Error("no log: no error")
	}
}
