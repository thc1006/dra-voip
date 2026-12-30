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
	"bytes"
	"context"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

const natModules = "nf_tables 1 0 - Live 0x0\nnf_conntrack 1 0 - Live 0x0\nnf_nat 1 0 - Live 0x0\n" +
	"nft_chain_nat 1 0 - Live 0x0\nnft_nat 1 0 - Live 0x0\n"

// natHost is m01Host with the NAT router, whose conntrack table has the
// caller's SIP flow.
func natHost(t *testing.T) *fake {
	ct := "ipv4 2 udp 17 29 src=10.77.11.21 dst=10.77.10.5 sport=5060 dport=5060 src=10.77.10.5 dst=10.77.10.21 sport=5060 dport=5060 mark=0 use=2\n"
	modules(t, natModules)
	return m01Host(t).
		on("run --pull=never --name dravoip-g0a-inputs-nft-helper", fixed(tarOf(t, map[string]string{"sbom.txt": nftHelperSBOM}), nil)).
		on("container inspect --format {{.Image}} dravoip-g0a-nat", fixed(fakeID(NftHelperImage)+"\n", nil)).
		on("network connect ", fixed("", nil)).
		on("network inspect --format {{.NetworkInterface}} dravoip-g0a-nat", fixed("podman10\n", nil)).
		on("unshare --rootless-netns ip -s -j link show podman10", fixed(strings.ReplaceAll(linkStats("0"), "podman4", "podman10"), nil)).
		on("unshare --rootless-netns ip -o link show podman10", fixed(strings.ReplaceAll(linkPromisc, "podman4", "podman10"), nil)).
		on("exec dravoip-g0a-nat nft list ruleset", fixed("table ip dravoip_nat {}\n", nil)).
		on("exec dravoip-g0a-nat cat /proc/net/nf_conntrack", fixed(ct, nil)).
		on("network exists dravoip-g0a-nat", fixed("", nil)).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a-nat`, fixed("r1\n", nil)).
		on("network rm dravoip-g0a-nat", fixed("", nil))
}

// natDeps is m01Deps with a capture in which the NAT sends the caller's
// SIP from port sip and its RTP from port rtp, each if not 0.
func natDeps(t *testing.T, f *fake, sip, rtp uint16) deps {
	d := m01Deps(t, f)
	p := newPcapFile(t)
	out := netip.MustParseAddr("10.77.10.21")
	// Decoys first: ua-b's SIP and RTP, and RTP from the NAT to no relay.
	ub := netip.MustParseAddr("10.77.10.22")
	media := append([]byte{0x80, 0}, make([]byte, 170)...)
	p.udp(netip.AddrPortFrom(ub, 5060), sipKam, sipMsg("REGISTER sip:10.77.10.5 SIP/2.0", "1 REGISTER", "c0", "ua-b", ""))
	p.udp(netip.AddrPortFrom(ub, 4000), netip.MustParseAddrPort("10.77.10.11:20002"), media)
	p.udp(netip.AddrPortFrom(out, 7078), netip.AddrPortFrom(ub, 4000), media)
	if sip != 0 {
		p.udp(netip.AddrPortFrom(out, sip), sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	}
	if rtp != 0 {
		// RTCP from the next port comes first, as pjsua sent it on the podman test host.
		rtcp := append([]byte{0x81, 200}, make([]byte, 26)...)
		p.udp(netip.AddrPortFrom(out, rtp+1), netip.MustParseAddrPort("10.77.10.11:20001"), rtcp)
		p.udp(netip.AddrPortFrom(out, rtp), netip.MustParseAddrPort("10.77.10.11:20000"), media)
	}
	command := d.td.Command
	d.td.Command = func(bridge string) *exec.Cmd {
		cmd := command(bridge)
		cmd.Args[len(cmd.Args)-1] = p.path
		return cmd
	}
	return d
}

func TestRunNAT(t *testing.T) {
	f := natHost(t)
	d := natDeps(t, f, 40001, 40002)
	var at netip.AddrPort
	d.waitCallEnd = func(_ context.Context, _ string, caller netip.AddrPort, _ <-chan struct{}, _ time.Duration) (time.Time, error) {
		at = caller
		return time.Now(), nil
	}
	dir := runDir(t)
	s, err := runNAT(t.Context(), d, dir, "r1", m01, nat.Rewrite, false)
	if err != nil {
		t.Fatal(err)
	}
	if nc := s.Setup.NATCapture; s.Setup.NATBridge != "podman10" || nc.Start.IsZero() || nc.End.Before(nc.Start) || nc.Tcpdump == "" || len(nc.Argv) == 0 ||
		!nc.Stop.Signaled || nc.SignalAt.Before(nc.Start) || nc.SignalAt.After(nc.End) {
		t.Errorf("NAT capture on %q recorded as %+v; want its bridge, times with the signal between, versions and argv", s.Setup.NATBridge, nc)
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
	for _, name := range []string{"nat/ruleset.nft", "nat/ruleset-setup.txt", "nat/conntrack-sip.txt", "nat/conntrack-end.txt", "capture/nat-inside.pcap",
		natInsideExit, natPromiscFile, natLinkStatsFiles[0], natLinkStatsFiles[1]} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
}

// With ctevents, the router runs it and the run waits until it listens.
func TestRunNATCtevents(t *testing.T) {
	const loaded = natModules + "nf_conntrack_netlink 1 0 - Live 0x0\n"
	f := natHost(t).on("logs dravoip-g0a-nat", fixed("listening\n", nil))
	modules(t, loaded)
	d := natDeps(t, f, 5060, 4000)
	d.ctevents = "/bin/ctevents"
	if _, err := runNAT(t.Context(), d, runDir(t), "r1", m01, nat.Preserve, false); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	argvHas(t, c, run("nat "), "-v /bin/ctevents:/ctevents:ro", "trap exit TERM; /ctevents & sleep infinity & wait")
	if index(t, c, "logs dravoip-g0a-nat") > index(t, c, "exec dravoip-g0a-nat nft -f /nat/ruleset.nft") {
		t.Errorf("the ruleset loaded before ctevents listened; calls %q", c)
	}
	f = natHost(t).on("logs dravoip-g0a-nat", fixed("ctevents: permission denied\n", nil))
	modules(t, loaded)
	d = natDeps(t, f, 5060, 4000)
	d.ctevents, d.logWait = "/bin/ctevents", 100*time.Millisecond
	_, err := runNAT(t.Context(), d, runDir(t), "r1", m01, nat.Preserve, false)
	wantErr(t, err, "dravoip-g0a-nat ctevents listening")
}

func TestRunNATWrongMapping(t *testing.T) {
	// SIP keeps its port, RTP does not.
	f := natHost(t)
	_, err := runNAT(t.Context(), natDeps(t, f, 5060, 40002), runDir(t), "r1", m01, nat.Preserve, false)
	wantErr(t, err, "ua-a's RTP through the NAT", "mapped to port 40002 in mode preserve")
	index(t, f.calls(), "network rm dravoip-g0a-nat")
}

func TestRunNATNoFlow(t *testing.T) {
	old := natWait
	t.Cleanup(func() { natWait = old })
	natWait = 100 * time.Millisecond
	_, err := runNAT(t.Context(), natDeps(t, natHost(t), 0, 0), runDir(t), "r1", m01, nat.Preserve, false)
	wantErr(t, err, "dravoip-g0a-ua-a's SIP through the NAT", "no datagram from the NAT")
}

// TestRunNATNoConntrackFile: a kernel without the conntrack proc file
// leaves a note in place of the table, and the run goes on.
func TestRunNATNoConntrackFile(t *testing.T) {
	f := natHost(t).on("exec dravoip-g0a-nat cat /proc/net/nf_conntrack", fixed("", exit(1)))
	dir := runDir(t)
	if _, err := runNAT(t.Context(), natDeps(t, f, 5060, 4000), dir, "r1", m01, nat.Preserve, false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "nat/conntrack-end.txt")); err != nil || !strings.HasPrefix(string(b), "not read: ") {
		t.Errorf("nat/conntrack-end.txt = %q, %v", b, err)
	}
}

func TestRunNATModules(t *testing.T) {
	for _, tc := range []struct {
		name, loaded, ctevents, want string
	}{
		{"no NAT", "nf_tables 1 0 - Live 0x0\n", "", "nf_conntrack and nf_nat and nft_chain_nat and nft_nat not loaded"},
		{"no conntrack events", natModules, "/bin/ctevents", "kernel-module: nf_conntrack_netlink not loaded"},
	} {
		f := natHost(t)
		modules(t, tc.loaded)
		d := natDeps(t, f, 5060, 4000)
		d.ctevents = tc.ctevents
		s, err := runNAT(t.Context(), d, runDir(t), "r1", m01, nat.Preserve, false)
		wantErr(t, err, tc.want)
		if len(s.NotStarted) != 1 {
			t.Errorf("%s: NotStarted %q, want the modules", tc.name, s.NotStarted)
		}
	}
}

func TestRunNATDropReturn(t *testing.T) {
	f := natHost(t)
	dir := runDir(t)
	if _, err := runNAT(t.Context(), natDeps(t, f, 40001, 40002), dir, "r1", m01, nat.Rewrite, true); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "nat/ruleset.nft"))
	if want := "ip daddr 10.77.11.21 udp dport 4000 counter drop"; err != nil || !strings.Contains(string(b), want) {
		t.Errorf("nat/ruleset.nft = %q, %v; want it to hold %q", b, err, want)
	}
}

// natRunDir is goodRunDir with ua-a behind the NAT in mode rewrite: its
// SDP names 10.77.11.21:4000, inside the NAT, and the bridge shows its
// SIP from port 40725 and its RTP and RTCP from 40487 and 40488. The
// capture inside the NAT lacks the datagrams, named by their G0a
// addresses, that lost reports, if it is not nil.
func natRunDir(t *testing.T, lost func(capture.UDP) bool) string {
	t.Helper()
	dir := goodRunDir(t, func(*pcapFile) {})
	natCaptures(t, dir, lost)
	return dir
}

// natCaptures replaces the bridge capture in dir by natRunDir's and adds
// the capture inside the NAT, with a tcpdump stderr that counts its frames.
func natCaptures(t *testing.T, dir string, lost func(capture.UDP) bool) {
	t.Helper()
	bridge := filepath.Join(dir, "capture/bridge.pcap")
	if err := os.Remove(bridge); err != nil {
		t.Fatal(err)
	}
	out, in := newPcapFileAt(t, bridge), newPcapFileAt(t, filepath.Join(dir, "capture/nat-inside.pcap"))
	ua := sipA.Addr()
	inner := func(a netip.AddrPort) netip.AddrPort {
		return netip.AddrPortFrom(netip.MustParseAddr("10.77.11.21"), a.Port())
	}
	outer := func(a netip.AddrPort) netip.AddrPort {
		return netip.AddrPortFrom(ua, map[uint16]uint16{5060: 40725, 4000: 40487, 4001: 40488}[a.Port()])
	}
	var udps []capture.UDP
	for _, s := range sipSteps() {
		udps = append(udps, capture.UDP{Src: s.src, Dst: s.dst, Payload: bytes.ReplaceAll(s.msg, []byte("IN IP4 10.77.10.21"), []byte("IN IP4 10.77.11.21"))})
	}
	for _, u := range slices.Concat(udps, rtpFlow(), ngFlow()) {
		seen := lost == nil || !lost(u)
		// Both captures see a datagram at the same time.
		in.at = out.at
		switch {
		case u.Src.Addr() == ua:
			if seen {
				in.udp(inner(u.Src), u.Dst, u.Payload)
			}
			out.udp(outer(u.Src), u.Dst, u.Payload)
		case u.Dst.Addr() == ua:
			out.udp(u.Src, outer(u.Dst), u.Payload)
			if seen {
				in.udp(u.Src, inner(u.Dst), u.Payload)
			}
		default:
			out.udp(u.Src, u.Dst, u.Payload)
		}
	}
	_, st, err := capture.ReadUDP(filepath.Join(dir, natInsidePcap))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, natInsideStderr, evidenceStderr(st.Frames, 0))
}

func TestAnalyzeNAT(t *testing.T) {
	dir := natRunDir(t, nil)
	checks := AnalyzeNAT(dir, topology.G0a(), m01, nat.Rewrite)
	if f := failed(checks); len(checks) != analyzeChecks+4 || len(f) > 0 {
		t.Errorf("%d checks, want %d; failed: %v", len(checks), analyzeChecks+4, f)
	}
	want := "10.77.11.21:4000 to 10.77.10.11:20002 as 10.77.10.21:40487: 60 out, 60 in, 0 not forwarded"
	if c := checks[len(checks)-2]; c.Name != "nat mapping" || !strings.Contains(c.Detail, want) {
		t.Errorf("check %q (%s), want nat mapping with %q", c.Name, c.Detail, want)
	}
	// rtpFlow writes the RTP to ua-a 60 packets of 20 ms after its first.
	want = "60 packets, 60 distinct, timestamps span 9440 (1.18 s), SSRC 0x2; first back 1.2s after the first out"
	if c := checks[len(checks)-1]; c.Name != "nat rtp relay-1 to ua-a" || c.Detail != want {
		t.Errorf("last check %q (%s), want nat rtp relay-1 to ua-a (%s)", c.Name, c.Detail, want)
	}
	// Analyze looks for the caller at its G0a address.
	wantOnly(t, failed(analyze(dir)), slices.Concat(sipCheckNames, []string{"rtp ua-a to relay-1", "rtp relay-1 to ua-a",
		"rtp ua-b to relay-1", "rtp relay-1 to ua-b", "ng offer", "ng answer", "ng delete", "ng other relays"})...)
	f := failed(AnalyzeNAT(dir, topology.G0a(), m01, nat.Preserve))
	wantOnly(t, f, "nat mapping")
	if err := f["nat mapping"]; err == nil || !strings.Contains(err.Error(), "10.77.11.21:5060 is mapped to port 40725 in mode preserve") {
		t.Errorf("nat mapping in mode preserve: %v", err)
	}
}

func TestAnalyzeNATDropReturn(t *testing.T) {
	dir := natRunDir(t, func(u capture.UDP) bool { return u.Dst == rtpLegs.Caller })
	f := failed(AnalyzeNAT(dir, topology.G0a(), m01, nat.Rewrite))
	wantOnly(t, f, "nat rtp relay-1 to ua-a")
	if err := f["nat rtp relay-1 to ua-a"]; err != nil && err.Error() != "no RTP on UDP 10.77.10.11:20002 to 10.77.11.21:4000" {
		t.Errorf("nat rtp relay-1 to ua-a: %v", err)
	}
}

// A caller that hears nothing for its first second, as when the relay
// sends to its inside address, fails only the start check.
func TestAnalyzeNATQuietStart(t *testing.T) {
	dir := natRunDir(t, nil)
	s := slices.Concat(make([]int16, 8000), tone.Sine(tone.Frequencies[1], ToneAmplitude, 0, 8000, 2*8000))
	if err := wav.Write(filepath.Join(dir, "ua-a/out/rec.wav"), 8000, s); err != nil {
		t.Fatal(err)
	}
	writePoll(t, filepath.Join(dir, "ua-a/out"))
	f := failed(AnalyzeNAT(dir, topology.G0a(), m01, nat.Rewrite))
	wantOnly(t, f, "ua-a tone start")
	if err := f["ua-a tone start"]; err == nil || err.Error() != "1031 Hz under the floor in 50 of the first 150 stretches of 20 ms" {
		t.Errorf("ua-a tone start: %v", err)
	}
}

// Without the caller's RTP inside the NAT, the RTP back to it is still
// checked, but no delay from the first out is given.
func TestAnalyzeNATNoCallerRTPInside(t *testing.T) {
	dir := natRunDir(t, func(u capture.UDP) bool { return u.Src == rtpLegs.Caller })
	checks := AnalyzeNAT(dir, topology.G0a(), m01, nat.Rewrite)
	want := "60 packets, 60 distinct, timestamps span 9440 (1.18 s), SSRC 0x2"
	if c := checks[len(checks)-1]; c.Name != "nat rtp relay-1 to ua-a" || c.Err != nil || c.Detail != want {
		t.Errorf("last check %q: %v (%s), want nat rtp relay-1 to ua-a passed (%s)", c.Name, c.Err, c.Detail, want)
	}
}

func TestAnalyzeNATNoCaller(t *testing.T) {
	c := Call{Caller: "ua-x", Callee: "ua-b", Duration: m01.Duration}
	f := failed(AnalyzeNAT(natRunDir(t, nil), topology.G0a(), c, nat.Rewrite))
	if err := f["nat mapping"]; err == nil || !strings.Contains(err.Error(), `no UA "ua-x"`) {
		t.Errorf("nat mapping: %v, want no UA \"ua-x\"", err)
	}
}

// Datagrams between the callee and the NAT's outside address that no
// flow explains pass on no path the relay is on. Those of a flow are
// CheckRTP's, at the caller's inside address.
func TestAnalyzeNATDirect(t *testing.T) {
	udp := func(src, dst string, b byte) capture.UDP {
		return capture.UDP{Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: []byte{0x80, b}}
	}
	for _, tc := range []struct {
		name           string
		inside, bridge []capture.UDP
		want           string
	}{
		{"two", nil, []capture.UDP{udp("10.77.10.22:4000", "10.77.10.21:4000", 0), udp("10.77.10.21:7078", "10.77.10.22:4000", 1)},
			"2 datagrams between 10.77.10.21 and 10.77.10.22"},
		{"one", nil, []capture.UDP{udp("10.77.10.22:4000", "10.77.10.21:4000", 0)}, "1 datagrams between 10.77.10.21 and 10.77.10.22"},
		{"one, and one of a flow", []capture.UDP{udp("10.77.11.21:4000", "10.77.10.22:4000", 2)},
			[]capture.UDP{udp("10.77.10.21:40487", "10.77.10.22:4000", 2), udp("10.77.10.22:4000", "10.77.10.21:4000", 0)},
			"1 datagrams between 10.77.11.21 and 10.77.10.22\n1 datagrams between 10.77.10.21 and 10.77.10.22"},
	} {
		dir := natRunDir(t, nil)
		for name, udps := range map[string][]capture.UDP{"capture/nat-inside.pcap": tc.inside, "capture/bridge.pcap": tc.bridge} {
			f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			p := &pcapFile{t: t, f: f, w: pcapgo.NewWriter(f), at: time.Unix(1764806500, 0)}
			for _, u := range udps {
				p.udp(u.Src, u.Dst, u.Payload)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		f := failed(AnalyzeNAT(dir, topology.G0a(), m01, nat.Rewrite))
		if err := f["rtp no direct path"]; len(f) != 1 || err == nil || err.Error() != tc.want {
			t.Errorf("%s: failed %v, want only rtp no direct path: %s", tc.name, f, tc.want)
		}
	}
}

// natRun is the run.json of a baseline run of N02 rewrite, as g0run
// variant writes it before the oracle judges it, with edit, if set,
// applied to the directory and the evidence input last.
func natRun(t *testing.T, edit func(dir string, in *EvidenceInput)) (runjson.Run, string) {
	t.Helper()
	return smokeRunIn(t, func(dir string, in *EvidenceInput) {
		natCaptures(t, dir, nil)
		for name, s := range map[string]string{natInsideExit: "0\n",
			natPromiscFile: "2025-12-04T00:00:00Z on\n", natLinkStatsFiles[0]: linkStats("0"), natLinkStatsFiles[1]: linkStats("0")} {
			writeFile(t, dir, name, s)
		}
		hs := HostState{Bridge: runjson.BridgeFlags{Name: "podman4"}, Ruleset: runjson.Ruleset{RulesetSHA256: runjson.SHA256(strings.Repeat("ab", 32))},
			Containers: &runjson.Containers{Running: 6, Internal: 6}}
		for _, f := range HostStateFiles {
			if err := WriteHostState(filepath.Join(dir, f), hs); err != nil {
				t.Fatal(err)
			}
		}
		behind, n, err := NATTopology(topology.G0a(), "ua-a", nat.Rewrite)
		if err != nil {
			t.Fatal(err)
		}
		s := &in.Session.Setup
		s.NATBridge, s.NATCapture = "podman10", s.Capture
		o := runjson.Outcome{Declared: "pass", Reasons: []runjson.Reason{"execution/not-judged: g0run does not judge runs"}}
		in.CaseID, in.Variant, in.Purpose, in.Topology, in.NAT = "N02", "rewrite", "baseline", behind, &n
		in.Outcome, in.Seed, in.OracleSHA256 = &o, &runjson.Seed{Value: 1}, runjson.SHA256(strings.Repeat("ab", 32))
		if edit != nil {
			edit(dir, in)
		}
	})
}

// A NAT run's run.json has both captures, each with its health, and the
// call's directions, read through the NAT.
func TestEvidenceNAT(t *testing.T) {
	r, dir := natRun(t, nil)
	r.Smoke = nil
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	var ids []runjson.ID
	for _, h := range r.CaptureHealth {
		ids = append(ids, h.Capture)
	}
	if len(r.Captures) != 2 || r.Captures[1].ID != NATInsideID || r.Captures[1].Interface != "podman10" ||
		!slices.Equal(ids, []runjson.ID{"bridge", NATInsideID}) || len(r.Directions) != 2 {
		t.Errorf("captures %+v, health of %q, %d directions; want bridge and %s with health, 2 directions", r.Captures, ids, len(r.Directions), NATInsideID)
	}
	for _, h := range r.CaptureHealth {
		if !h.Whole() {
			t.Errorf("%s is not whole: %+v", h.Capture, h)
		}
	}
	// The callee's ACK does not pass the NAT: the connect is the bridge's.
	if h := r.CaptureHealth[1]; !h.Ready.OK || h.Ready.ConnectAt == nil || *h.Ready.ConnectAt != *r.CaptureHealth[0].Ready.ConnectAt ||
		h.Continuity.Control != "ua-a rtp" || !h.Stop.OK {
		t.Errorf("health inside the NAT %+v, want ready at the bridge's connect and stopped, by ua-a's RTP", h)
	}
}

// Without a record of the bridge capture, the capture inside the NAT is
// not judged as the bridge, by the callee's RTP.
func TestEvidenceNATNoBridgeRecord(t *testing.T) {
	r, _ := natRun(t, func(dir string, _ *EvidenceInput) {
		if err := os.Remove(filepath.Join(dir, promiscFile)); err != nil {
			t.Fatal(err)
		}
	})
	if len(r.Captures) != 1 || r.Captures[0].ID != NATInsideID || len(r.CaptureHealth) != 0 {
		t.Errorf("captures %+v, health %+v; want nat-inside alone, without health", r.Captures, r.CaptureHealth)
	}
}

// A capture inside the NAT that is not whole marks the loss counts.
func TestEvidenceNATInsideIncomplete(t *testing.T) {
	r, _ := natRun(t, func(_ string, in *EvidenceInput) { in.Session.Setup.NATCapture.SignalAt = time.Time{} })
	for _, d := range r.Directions {
		if got := d.Loss.SenderToRelay.CaptureIncomplete; !slices.Equal(got, []runjson.ID{NATInsideID}) {
			t.Errorf("%s to %s: capture incomplete %q, want only %s", d.From, d.To, got, NATInsideID)
		}
	}
	if len(r.Directions) != 2 {
		t.Errorf("%d directions, want 2", len(r.Directions))
	}
}

// Without the caller's INVITE inside the NAT, the capture there is not
// ready, timed from the run's start.
func TestEvidenceNATInsideNoInvite(t *testing.T) {
	r, _ := natRun(t, func(dir string, _ *EvidenceInput) {
		natCaptures(t, dir, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("INVITE ")) })
	})
	if len(r.CaptureHealth) != 2 {
		t.Fatalf("health %+v, want the bridge's and %s's", r.CaptureHealth, NATInsideID)
	}
	if h := r.CaptureHealth[1]; h.Capture != NATInsideID || h.Ready.OK || !h.Ready.CallStartAt.Equal(r.Start) {
		t.Errorf("health inside the NAT %+v, want not ready, from the run's start %s", h, r.Start)
	}
}

func TestAnalyzeNATNoInside(t *testing.T) {
	dir := natRunDir(t, nil)
	if err := os.Remove(filepath.Join(dir, "capture/nat-inside.pcap")); err != nil {
		t.Fatal(err)
	}
	f := failed(AnalyzeNAT(dir, topology.G0a(), m01, nat.Rewrite))
	if f["nat inside capture read"] == nil || f["nat mapping"] == nil || f["sip offer from caller"] == nil {
		t.Errorf("failed %v, want the inside capture, the mapping and the SIP checks", f)
	}
	if err := f["nat mapping"]; err != nil && err.Error() != "no datagram crossed the NAT" {
		t.Errorf("nat mapping: %v, want no datagram crossed the NAT", err)
	}
}
