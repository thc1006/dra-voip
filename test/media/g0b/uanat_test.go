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

package g0b

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	n01 = &Item{Item: baseline.Item{CaseID: "N01", Variant: "preserve"}}
	n02 = &Item{Item: baseline.Item{CaseID: "N02", Variant: "rewrite"}}
	cut = &Item{Item: baseline.Item{CaseID: "N02", Variant: "return-dropped"}}
)

// The NAT is up before the captures start and its state is kept once the
// call has ended; a NAT that does not start stops the run.
func TestStepsNAT(t *testing.T) {
	o := &fakeOps{g2: true}
	runFakeItem(t, o, n01)
	var got []string
	for _, s := range o.steps {
		if slices.Contains([]string{"push", "startNAT", "startCaptures", "call", "saveNAT call", "pull"}, s) {
			got = append(got, s)
		}
	}
	if want := []string{"push", "startNAT", "startCaptures", "call", "saveNAT call", "pull"}; !slices.Equal(got, want) {
		t.Errorf("steps %q, want %q", got, want)
	}
	o = &fakeOps{g2: true, fail: map[string]error{"startNAT": errors.New("no namespace")}}
	s, _ := runFakeItem(t, o, n01)
	if slices.Contains(o.steps, "startCaptures") || !slices.Contains(o.steps, "teardown") || !strings.Contains(strings.Join(s.Gates.NotStarted, " "), "nat: no namespace") {
		t.Errorf("without a NAT: steps %q, not started %q", o.steps, s.Gates.NotStarted)
	}
	o = &fakeOps{g2: true}
	if runFakeItem(t, o, nil); slices.Contains(o.steps, "startNAT") {
		t.Errorf("M01's steps %q start a NAT", o.steps)
	}
}

// startNAT makes the namespace on ua-1 and keeps the NAT's ruleset and
// conntrack table; the teardown removes them after ua-a's container.
func TestStartNAT(t *testing.T) {
	flow := "ipv4     2 udp      17 117 src=10.77.1.21 dst=10.77.0.11 sport=4000 dport=20002 src=10.77.0.11 dst=10.77.0.21 sport=20002 dport=4000 [ASSURED] mark=0 zone=0 use=2\n"
	up := false
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		if where != "ua-1" || argv[0] != "sudo" {
			return "", nil, argv[0] == "sh" || strings.Contains(strings.Join(argv, " "), "kubectl")
		}
		switch cmd := strings.Join(argv[2:], " "); {
		case strings.HasPrefix(cmd, "ip netns add"):
			up = true
		case strings.HasPrefix(cmd, "ip netns delete"):
			up = false
		case cmd == "ip netns list" && up:
			return lab.UANatNetns + "\n", nil, true
		case cmd == "nft list table ip dravoip_nat":
			return "table ip dravoip_nat {\n}\n", nil, true
		case cmd == "cat /proc/net/nf_conntrack":
			return flow, nil, true
		}
		return "", nil, true
	}
	d := testDeps(t, f)
	d.G2 = true
	rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: n01}
	if err := (labOps{d}).startNAT(t.Context(), rc); err != nil || !up {
		t.Fatalf("startNAT: %v, namespace %v", err, up)
	}
	if err := (labOps{d}).startNAT(t.Context(), RunContext{Dir: t.TempDir(), Item: n02}); err != nil ||
		!strings.Contains(strings.Join(f.calls, "\n"), "snat to 10.77.0.21:40000-40999") {
		t.Errorf("startNAT of N02: %v, commands %q; want a NAT that rewrites the port", err, f.calls)
	}
	for name, want := range map[string]string{"ruleset-setup.txt": "table ip dravoip_nat {\n}\n", "conntrack-setup.txt": flow} {
		if b, err := os.ReadFile(filepath.Join(rc.Dir, "nat", name)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v; want %q", name, b, err, want)
		}
	}
	if err := (labOps{d}).startNAT(t.Context(), RunContext{Dir: t.TempDir(), Item: cut}); err != nil ||
		!strings.Contains(strings.Join(f.calls, "\n"), "ip daddr 10.77.1.21 udp dport 4000 counter drop") {
		t.Errorf("startNAT of N02 return-dropped: %v, commands %q; want a NAT that drops ua-a's RTP", err, f.calls)
	}
	flow = "ipv4     2 udp      17 x src=10.77.1.21\n"
	if err := (labOps{d}).saveNAT(t.Context(), rc, "call"); err == nil || !strings.Contains(err.Error(), "the NAT's conntrack") {
		t.Errorf("a bad conntrack line: %v, want an error", err)
	}
	f.calls = nil
	_, _ = labOps{d}.teardown(context.Background(), rc)
	rm := slices.IndexFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "ua-1: ") && strings.Contains(c, "podman") && strings.Contains(c, "dravoip-g0b-ua-a")
	})
	del := slices.IndexFunc(f.calls, func(c string) bool { return strings.Contains(c, "ip netns delete") })
	if up || rm < 0 || del < rm {
		t.Errorf("after the teardown: namespace %v, commands %q; want it removed after ua-a's container", up, f.calls)
	}
}

// natRunDir is g2RunDir's run with ua-a behind the NAT, whose SDP names its
// address inside, with the capture inside the NAT.
func natRunDir(t *testing.T) string {
	t.Helper()
	outside, _, err := capture.ReadUDP(g2SIPNG)
	if err != nil {
		t.Fatal(err)
	}
	dir, outer, inner := t.TempDir(), netip.MustParseAddr("10.77.0.21"), netip.MustParseAddr("10.77.1.21")
	var inside []capture.UDP
	for i, u := range outside {
		u.Payload = bytes.ReplaceAll(u.Payload, []byte(outer.String()), []byte(inner.String()))
		outside[i] = u
		switch outer {
		case u.Src.Addr():
			u.Src = netip.AddrPortFrom(inner, u.Src.Port())
		case u.Dst.Addr():
			u.Dst = netip.AddrPortFrom(inner, u.Dst.Port())
		default:
			continue
		}
		inside = append(inside, u)
	}
	if err := os.MkdirAll(filepath.Join(dir, "capture"), 0o700); err != nil {
		t.Fatal(err)
	}
	pcap, stderr, exit, record := natFiles(dir)
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), outside)
	pcaptest.WriteUDP(t, pcap, inside)
	start, end := inside[0].At.Add(-time.Second), inside[len(inside)-1].At.Add(5*time.Second)
	writeFile(t, stderr, "tcpdump: listening on uanat0, link-type EN10MB (Ethernet)\n1 packet captured\n0 packets dropped by kernel\n")
	writeFile(t, exit, "0\n")
	writeFile(t, record, fmt.Sprintf(`{"Start":%q,"SignalAt":%q,"End":%q,"Tcpdump":"4.99.5","Libpcap":"1.10.5","Argv":["sh","-c","tcpdump --immediate-mode"],"Interface":"uanat0","LastWriteAt":%q}`,
		start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), end.Add(-time.Second).Format(time.RFC3339Nano)))
	return dir
}

// rewritten puts a port of mode Rewrite in place of ua-a's own in out.
func rewritten(out []capture.UDP) []capture.UDP {
	outer := netip.MustParseAddr("10.77.0.21")
	for i, u := range out {
		if u.Src.Addr() == outer {
			out[i].Src = netip.AddrPortFrom(outer, 40000+u.Src.Port()%1000)
		}
		if u.Dst.Addr() == outer {
			out[i].Dst = netip.AddrPortFrom(outer, 40000+u.Dst.Port()%1000)
		}
	}
	return out
}

// A caller whose NAT rewrites its SIP port is found at the port the NAT
// gave it: for the end of its call, which the callee hangs up, and for
// Kamailio's pick.
func TestCallAtMappedPort(t *testing.T) {
	top, dir := g2Topology(), natRunDir(t)
	pcap := filepath.Join(dir, "capture", "bridge.pcap")
	out, _, err := capture.ReadUDP(pcap)
	if err != nil {
		t.Fatal(err)
	}
	out = rewritten(out)
	for i, u := range out {
		// In the fixture it is ua-a that hangs up.
		if ua, _ := top.UA("ua-a"); bytes.Contains(u.Payload, []byte(" BYE\r\n")) && (u.Src.Addr() == ua.IP || u.Dst.Addr() == ua.IP) {
			out[i].Src, out[i].Dst = u.Dst, u.Src
		}
	}
	pcaptest.WriteUDP(t, pcap, out)
	n, _, err := n02.behind(top, "ua-a")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	close(ended)
	if end, err := (labOps{Deps{Topology: top}}).waitEnd(t.Context(), pcap, &n, m01, ended); err != nil || end.IsZero() {
		t.Errorf("waitEnd() = %v, %v; want the end of the call", end, err)
	}
	got, err := chosenTopology(dir, top, m01)
	if ua, _ := got.UA("ua-a"); err != nil || got.Sets["ua-a"] != 390960 || ua.IP != netip.MustParseAddr("10.77.0.21") {
		t.Errorf("chosenTopology() sets %v, ua-a at %s, %v; want ua-a outside in relay-1's set 390960", got.Sets, ua.IP, err)
	}
	writeFile(t, filepath.Join(dir, "capture", "nat-inside.pcap"), "")
	if _, err := chosenTopology(dir, top, m01); err == nil {
		t.Error("chosenTopology() without the datagrams inside: no error")
	}
}

// run.json has the capture inside the NAT, and the captures outside are
// read as ua-a sent and got their datagrams at its address inside.
func TestNATCapture(t *testing.T) {
	dir := natRunDir(t)
	var r runjson.Run
	in, n, err := natCapture(&r, dir, lab.G0b(), n01, g2Topology(), m01)
	if err != nil || len(r.Captures) != 1 {
		t.Fatalf("natCapture: %v, captures %+v", err, r.Captures)
	}
	if c := r.Captures[0]; c.ID != "nat-inside" || c.Host != "ua-1" || c.Interface != "uanat0" || c.Filter != "" || c.LastPacketAt == nil || !c.LastPacketAt.Equal(c.End.Add(-time.Second)) {
		t.Errorf("capture %+v, want ua-1's uanat0 with the last packet when it reached the host", c)
	}
	bridge := filepath.Join(dir, "capture", "bridge.pcap")
	if _, legs, ok := g0a.SIPCall(readTap(dir, bridge, n), in, m01); !ok || legs.Caller != netip.MustParseAddrPort("10.77.1.21:4000") {
		t.Errorf("the call through the NAT: %v, ua-a at %v; want 10.77.1.21:4000", ok, legs.Caller)
	}
	if _, _, ok := g0a.SIPCall(readTap(dir, bridge, nil), in, m01); ok {
		t.Error("the bridge holds ua-a's address inside before the NAT is undone")
	}
}

// Evidence reads an N01 run's captures through the NAT and names its files.
func TestEvidenceNAT(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.Item = &Item{Item: baseline.Item{CaseID: "N01", Variant: "preserve", Declared: "pass"}, OracleSHA256: strings.Repeat("b", 64)}
	rc.Item = s.Item
	for _, f := range evidenceFiles(rc, evidenceCall, false) {
		if strings.HasPrefix(f.id, "nat-") {
			writeFile(t, filepath.Join(rc.Dir, f.path), f.id+"\n")
		}
	}
	old := recordBridgeCalls
	t.Cleanup(func() { recordBridgeCalls = old })
	var at string
	recordBridgeCalls = func(_ *runjson.Run, _ string, t topology.Topology, _ []g0a.Call, _ []runjson.Marker, n *nat.NAT) error {
		at = fmt.Sprint(n != nil, " ", t.UAs[0].IP)
		return nil
	}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || at != "true 10.77.1.21" {
		t.Fatalf("the calls recorded %q, %v; want through the NAT with ua-a at 10.77.1.21", at, err)
	}
	for _, id := range []runjson.ID{"nat-inside-pcap", "nat-inside-stderr", "nat-ruleset-setup", "nat-conntrack-setup", "nat-ruleset-call", "nat-conntrack-call"} {
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == id }) {
			t.Errorf("run.json has no file %s", id)
		}
	}
}

// N01 is judged at the lab's taps, with ua-a at its address inside the NAT
// and the capture inside to undo the NAT by.
func TestAnalysisInputNAT(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, g0a.CallFile), `{"caller": "ua-a", "callee": "ua-b", "duration": "20s"}`)
	in := analysisInput(t, dir, n01.Item)
	ua, err := in.Topology.UA("ua-a")
	if err != nil || ua.IP != netip.MustParseAddr("10.77.1.21") || in.NAT == nil || in.HostPoints["ua-a"] != "tap-lm-ua-1" ||
		in.Points[0].ID != "tap-lm-cp" || in.Points[len(in.Points)-1] != offline.NATPoints[1] {
		t.Errorf("N01: ua-a %+v, %v, NAT %+v, points %+v, hosts %v; want ua-a inside, seen at ua-1's tap", ua, err, in.NAT, in.Points, in.HostPoints)
	}
	if in := analysisInput(t, dir, cut.Item); in.NAT == nil || in.NAT.DropReturn != netip.MustParseAddrPort("10.77.1.21:4000") || in.HostPoints["ua-a"] != "nat-inside" || in.HostPoints[offline.NATHost] != "tap-lm-ua-1" {
		t.Errorf("N02 return-dropped: NAT %+v, hosts %v; want its RTP dropped, ua-a seen inside and the NAT at ua-1's tap", in.NAT, in.HostPoints)
	}
	if in := analysisInput(t, dir, baseline.Item{CaseID: "M01"}); in.NAT != nil || len(in.Points) != 5 {
		t.Errorf("M01: NAT %+v, points %+v; want the taps alone", in.NAT, in.Points)
	}
}

// Without Kamailio's pick a G2 run of N01 is still read through the NAT,
// on the run's relays; a caller the run's topology lacks is an error.
func TestAnalysisInputNATNoPick(t *testing.T) {
	dir, top := t.TempDir(), topology.G0b()
	top.Relays = slices.Clone(top.Relays)
	top.Relays[0].NGPort = 16401
	writeCall(t, dir)
	writeFile(t, filepath.Join(dir, g0a.G2Cfg), "")
	if err := lab.WriteRecord(filepath.Join(dir, ownTopologyFile), top); err != nil {
		t.Fatal(err)
	}
	in := analysisInput(t, dir, n01.Item)
	ua, err := in.Topology.UA("ua-a")
	if err != nil || ua.IP != netip.MustParseAddr("10.77.1.21") || in.NAT == nil || !slices.Equal(in.NoPick, []string{"ua-a"}) || !slices.Equal(in.Topology.Relays, top.Relays) {
		t.Errorf("ua-a %+v, %v, NAT %+v, no pick %q, relays %+v; want ua-a inside on the run's relays, without a pick", ua, err, in.NAT, in.NoPick, in.Topology.Relays)
	}
	top.UAs = top.UAs[1:]
	if err := lab.WriteRecord(filepath.Join(dir, topologyFile), top); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalysisInput(dir, n01.Item, oracle.Params{}); err == nil || !strings.Contains(err.Error(), "ua-a") {
		t.Errorf("AnalysisInput() without ua-a in the topology: error %v, want one that names it", err)
	}
}

// A formal run of a NAT item passes only when its captures show ua-a's
// datagrams cross the NAT at the ports its mode gives, and its drop rule, if
// it has one, dropped some; a run that fails otherwise stays FAIL.
func TestJudgeFormalNAT(t *testing.T) {
	const drop = "\t\tip daddr 10.77.1.21 udp dport 4000 counter packets %d bytes 0 drop\n"
	offered := runjson.Judgment{ID: "path-offered", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	bridge, inside := "capture/bridge.pcap", "capture/nat-inside.pcap"
	rewrite := func(in, out []capture.UDP) ([]capture.UDP, []capture.UDP) {
		return in, rewritten(out)
	}
	for _, tc := range []struct {
		name   string
		it     *Item
		rules  string                                                     // of the NAT after the call
		change func(in, out []capture.UDP) ([]capture.UDP, []capture.UDP) // of the captures inside and outside the NAT
		failed bool
		want   runjson.VerdictValue
		reason string
	}{
		{"kept ports", n01, "", nil, false, "PASS", ""},
		{"another SIP port", n01, "", func(in, out []capture.UDP) ([]capture.UDP, []capture.UDP) {
			for i, u := range out {
				if u.Src == netip.MustParseAddrPort("10.77.0.21:5060") {
					out[i].Src = netip.MustParseAddrPort("10.77.0.21:1024")
				}
			}
			return in, out
		}, false, "INVALID", "execution/nat: 10.77.1.21:5060 is mapped to port 1024"},
		{"another RTP port", n01, "", func(in, out []capture.UDP) ([]capture.UDP, []capture.UDP) {
			u := in[len(in)-1]
			u.Src, u.Dst, u.Payload = netip.MustParseAddrPort("10.77.1.21:4000"), netip.MustParseAddrPort("10.77.0.11:30000"), []byte("rtp")
			in = append(in, u)
			u.Src = netip.MustParseAddrPort("10.77.0.21:1025")
			return in, append(out, u)
		}, false, "INVALID", "execution/nat: 10.77.1.21:4000 is mapped to port 1025"},
		{"nothing inside", n01, "", func(_, out []capture.UDP) ([]capture.UDP, []capture.UDP) { return nil, out }, false, "INVALID", "execution/nat: no datagram of ua-a crossed the NAT"},
		{"nothing inside, a failure", n01, "", func(_, out []capture.UDP) ([]capture.UDP, []capture.UDP) { return nil, out }, true, "FAIL", "content/packets"},
		{"N02, rewritten ports", n02, "", rewrite, false, "PASS", ""},
		{"N02, kept ports", n02, "", nil, false, "INVALID", "execution/nat: 10.77.1.21:5060 is mapped to port 5060, outside 40000-40999"},
		{"RTP dropped", cut, fmt.Sprintf(drop, 900), rewrite, false, "PASS", ""},
		{"none dropped", cut, fmt.Sprintf(drop, 0), rewrite, false, "INVALID", "execution/nat: the NAT dropped no RTP to ua-a"},
		{"no drop rule", cut, "table ip dravoip_nat {\n}\n", rewrite, false, "INVALID", "execution/nat: nat/ruleset-call.txt has no drop rule"},
		{"no ruleset", cut, "", rewrite, false, "INVALID", "execution/nat: open ./nat/ruleset-call.txt"},
		{"none dropped, a failure", cut, fmt.Sprintf(drop, 0), rewrite, true, "FAIL", "content/packets"},
	} {
		dir := formalDir(t, "", "{}", 0)
		if tc.it != n01 {
			taps := readCapture
			readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
				udps, st, err := taps(p)
				return rewritten(udps), st, err
			}
		}
		nd := natRunDir(t)
		if tc.change != nil {
			in, _, ierr := capture.ReadUDP(filepath.Join(nd, inside))
			out, _, oerr := capture.ReadUDP(filepath.Join(nd, bridge))
			if err := errors.Join(ierr, oerr); err != nil {
				t.Fatal(err)
			}
			in, out = tc.change(in, out)
			pcaptest.WriteUDP(t, filepath.Join(nd, inside), in)
			pcaptest.WriteUDP(t, filepath.Join(nd, bridge), out)
		}
		for _, f := range []string{bridge, inside, "run.json"} {
			from := nd
			if f == "run.json" {
				from = dir
			}
			b, err := os.ReadFile(filepath.Join(from, f))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, f), strings.Replace(string(b), `"caseID": "M01",`, fmt.Sprintf(`"caseID": %q, "variant": %q,`, tc.it.CaseID, tc.it.Variant), 1))
		}
		// cp's tap sees the call as the bridge does.
		if err := os.Rename(filepath.Join(nd, bridge), filepath.Join(dir, "capture", "tap-lm-cp.pcap")); err != nil {
			t.Fatal(err)
		}
		relist(t, dir)
		if tc.rules != "" {
			writeFile(t, filepath.Join(dir, "nat", "ruleset-call.txt"), tc.rules)
		}
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			kinds := m01Kinds
			if tc.it == cut {
				kinds = slices.Concat(kinds, []judge.Kind{judge.NegativeArrival, judge.NegativeAudio, judge.SenderEvidence, judge.Path})
			}
			s := seen(kinds...)
			for i := range s.Judgments {
				if j := &s.Judgments[i]; tc.failed && j.Kind == "packets" {
					j.Result, j.Reasons = "fail", []string{"content/packets: x"}
				}
			}
			return offline.Result{Seen: s}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{offered}, files, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if v := r.Verdict; v.Value != tc.want || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
			t.Errorf("%s: verdict %+v, want %s with %q", tc.name, *v, tc.want, tc.reason)
		}
	}
}
