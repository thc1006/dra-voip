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
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/nat"
)

const natModules = "nf_tables 1 0 - Live 0x0\nnf_conntrack 1 0 - Live 0x0\nnf_nat 1 0 - Live 0x0\n" +
	"nft_chain_nat 1 0 - Live 0x0\nnft_nat 1 0 - Live 0x0\n"

// natHost is m01Host with the NAT router, whose conntrack table maps the
// caller's SIP to port sip and its RTP to port rtp.
func natHost(t *testing.T, sip, rtp int) *fake {
	ct := "ipv4 2 udp 17 29 src=10.77.11.21 dst=10.77.10.5 sport=5060 dport=5060 src=10.77.10.5 dst=10.77.10.21 sport=5060 dport=" +
		strconv.Itoa(sip) + " mark=0 use=2\n" +
		"ipv4 2 udp 17 119 src=10.77.11.21 dst=10.77.10.11 sport=4000 dport=20000 src=10.77.10.11 dst=10.77.10.21 sport=20000 dport=" +
		strconv.Itoa(rtp) + " [ASSURED] mark=0 use=2\n"
	modules(t, natModules)
	return m01Host(t).
		on("run --pull=never --name dravoip-g0a-inputs-nft-helper", fixed(tarOf(t, map[string]string{"sbom.txt": nftHelperSBOM}), nil)).
		on("container inspect --format {{.Image}} dravoip-g0a-nat", fixed(fakeID(NftHelperImage)+"\n", nil)).
		on("network connect ", fixed("", nil)).
		on("network inspect --format {{.NetworkInterface}} dravoip-g0a-nat", fixed("podman10\n", nil)).
		on("exec dravoip-g0a-nat nft list ruleset", fixed("table ip dravoip_nat {}\n", nil)).
		on("exec dravoip-g0a-nat cat /proc/net/nf_conntrack", fixed(ct, nil)).
		on("network exists dravoip-g0a-nat", fixed("", nil)).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a-nat`, fixed("r1\n", nil)).
		on("network rm dravoip-g0a-nat", fixed("", nil))
}

func TestRunNAT(t *testing.T) {
	f := natHost(t, 40001, 40002)
	d := m01Deps(t, f)
	var at netip.AddrPort
	d.waitCallEnd = func(_ context.Context, _ string, caller netip.AddrPort, _ <-chan struct{}, _ time.Duration) (time.Time, error) {
		at = caller
		return time.Now(), nil
	}
	dir := runDir(t)
	if _, err := runNAT(t.Context(), d, dir, "r1", m01, nat.Rewrite); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, "network create --internal --subnet 10.77.10.0/24", run("kamailio "),
		"network create --internal --subnet 10.77.11.0/24 --route 10.77.10.0/24,10.77.11.2 ", run("nat "),
		"network connect --ip 10.77.11.2 dravoip-g0a-nat dravoip-g0a-nat", "capture start podman10", "exec dravoip-g0a-nat nft -f /nat/ruleset.nft",
		"exec dravoip-g0a-nat cat /proc/net/nf_conntrack", run("ua-b "), run("ua-a "),
		"rm -f dravoip-g0a-nat", "network rm dravoip-g0a-nat")
	if index(t, c, "network rm dravoip-g0a") < index(t, c, "network rm dravoip-g0a-nat") {
		t.Errorf("the G0a network went before the NAT's; calls %q", c)
	}
	if n := strings.Count(strings.Join(c, "\n"), "capture stop"); n != 2 {
		t.Errorf("%d capture stops, want 2; calls %q", n, c)
	}
	ua := slices.IndexFunc(c, func(s string) bool { return strings.HasPrefix(s, run("ua-a ")) })
	if !slices.Contains(c[ua:], "exec dravoip-g0a-nat cat /proc/net/nf_conntrack") {
		t.Errorf("the conntrack table was not read after ua-a started; calls %q", c)
	}
	abs, _ := filepath.Abs(dir)
	argvHas(t, c, run("nat "), "--network dravoip-g0a --ip 10.77.10.21 --cap-add NET_ADMIN",
		"--sysctl net.ipv4.ip_forward=1", "-v "+abs+"/nat:/nat:ro", fakeID(NftHelperImage)+" sh -c")
	argvHas(t, c, run("ua-a "), "--network dravoip-g0a-nat --ip 10.77.11.21", "--ip-addr=10.77.11.21", "sip:ua-b@10.77.10.22")
	if want := netip.MustParseAddrPort("10.77.10.21:40001"); at != want {
		t.Errorf("waited for the call end of %v, want %v", at, want)
	}
	for _, name := range []string{"nat/ruleset.nft", "nat/ruleset-setup.txt", "nat/conntrack-sip.txt", "nat/conntrack-end.txt", "capture/nat-inside.pcap"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
}

func TestRunNATWrongMapping(t *testing.T) {
	// SIP keeps its port, RTP does not.
	f := natHost(t, 5060, 40002)
	_, err := runNAT(t.Context(), m01Deps(t, f), runDir(t), "r1", m01, nat.Preserve)
	wantErr(t, err, "ua-a's RTP through the NAT", "mapped to port 40002 in mode preserve")
	index(t, f.calls(), "network rm dravoip-g0a-nat")
}

func TestRunNATNoFlow(t *testing.T) {
	f := natHost(t, 5060, 4000).on("exec dravoip-g0a-nat cat /proc/net/nf_conntrack", fixed("", nil))
	clk := &fakeClock{t: time.Now()}
	d := m01Deps(t, f)
	d.now, d.sleep = clk.now, clk.sleep
	_, err := runNAT(t.Context(), d, runDir(t), "r1", m01, nat.Preserve)
	wantErr(t, err, "dravoip-g0a-ua-a's SIP through the NAT", "no flow from 10.77.11.21:5060")
}

func TestRunNATModules(t *testing.T) {
	f := natHost(t, 5060, 4000)
	modules(t, "nf_tables 1 0 - Live 0x0\n")
	s, err := runNAT(t.Context(), m01Deps(t, f), runDir(t), "r1", m01, nat.Preserve)
	wantErr(t, err, "nf_conntrack and nf_nat and nft_chain_nat and nft_nat not loaded")
	if len(s.NotStarted) != 1 {
		t.Errorf("NotStarted %q, want the modules", s.NotStarted)
	}
}
