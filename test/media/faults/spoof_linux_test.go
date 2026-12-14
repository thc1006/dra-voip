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

package faults

import (
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// TestHoldsBehindAntiSpoofingInNetns loads the lab table with the
// anti-spoofing rules of ua-1's and ua-2's taps, then a hold of ua-2's
// RTP, and checks that the hold still sees ua-2's own packets and that a
// frame ua-1 sends from ua-2's address is dropped and counted. It runs as
// TestHoldsInNetns does.
func TestHoldsBehindAntiSpoofingInNetns(t *testing.T) {
	if os.Getenv(netnsChild) == "1" {
		holdsBehindAntiSpoofing(t)
		return
	}
	if os.Getenv("CI") != "true" {
		t.Skip("creates nftables objects; runs only with CI=true")
	}
	cmd := exec.CommandContext(t.Context(), "unshare", "--user", "--map-root-user", "--net", "--",
		os.Args[0], "-test.run=^TestHoldsBehindAntiSpoofingInNetns$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), netnsChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestHoldsBehindAntiSpoofingInNetns") {
		t.Fatalf("in a new network namespace: %v\n%s", err, out)
	}
}

func holdsBehindAntiSpoofing(t *testing.T) {
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("ip", "link", "add", "br0", "type", "bridge")
	for _, vm := range []string{"cp", "ua-1", "ua-2"} {
		run("ip", "link", "add", "lm-"+vm, "master", "br0", "type", "veth", "peer", "name", "p-"+vm)
		// IPv6 neighbor discovery from the peer would add to the counts.
		if err := os.WriteFile("/proc/sys/net/ipv6/conf/p-"+vm+"/disable_ipv6", []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
		run("ip", "link", "set", "lm-"+vm, "up")
		run("ip", "link", "set", "p-"+vm, "up")
	}
	run("ip", "link", "set", "br0", "up")
	table := filepath.Join(t.TempDir(), "table.nft")
	cfg := lab.TableConfig{
		UATaps:   []lab.Tap{{Name: "lm-ua-1", IPs: []netip.Addr{netip.MustParseAddr("10.77.0.21")}}, {Name: "lm-ua-2", IPs: []netip.Addr{ua}}},
		ProbeTap: "lm-ua-1",
	}
	if err := os.WriteFile(table, []byte(lab.LabTable(cfg)), 0o600); err != nil {
		t.Fatal(err)
	}
	run("nft", "-f", table)
	sdp, err := sipmsg.ParseSDP([]byte("v=0\r\nc=IN IP4 10.77.0.22\r\nm=audio 4000 RTP/AVP 0\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	media, err := MediaMatch("lm-ua-2", sdp)
	if err != nil {
		t.Fatal(err)
	}
	run("nft", `add rule bridge dravoip_lab pre `+media+` counter drop comment "dravoip:media-b"`)

	cpLink, ua1Link, ua2Link := linkSocket(t, "p-cp"), linkSocket(t, "p-ua-1"), linkSocket(t, "p-ua-2")
	to := netip.AddrPortFrom(cp, 20000)
	for _, port := range []uint16{4000, 4001, 4002} {
		ua2Link.send(t, netip.AddrPortFrom(ua, port), to, fmt.Sprint("rtp from ", port))
	}
	ua1Link.send(t, netip.AddrPortFrom(ua, 4002), to, "rtp from ua-1")
	if got, want := cpLink.received(t), []string{"rtp from 4002"}; !slices.Equal(got, want) {
		t.Errorf("cp got %q, want %q", got, want)
	}
	listing := run("nft", "list", "table", "bridge", "dravoip_lab")
	for id, n := range map[string]int{"media-b": 2, "spoof-lm-ua-1": 1, "spoof-lm-ua-2": 0} {
		if !regexp.MustCompile(fmt.Sprintf(`counter packets %d .* comment "dravoip:%s"`, n, id)).MatchString(listing) {
			t.Errorf("rule %s did not count %d packets:\n%s", id, n, listing)
		}
	}
}
