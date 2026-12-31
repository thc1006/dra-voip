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
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// udpPCAP is a pcap of one datagram from src to 10.77.0.11, or of none.
func udpPCAP(t *testing.T, src string) []byte {
	t.Helper()
	if src == "" {
		return pcapOf(t, nil)
	}
	from := netip.AddrPortFrom(netip.AddrFrom4([4]byte(topologyIP(t, src))), 4000)
	return pcapOf(t, []capture.UDP{{At: time.Date(2026, 12, 10, 8, 0, 3, 0, time.UTC), Src: from,
		Dst: netip.MustParseAddrPort("10.77.0.11:20000"), Payload: []byte("rtp")}})
}

// pcapOf is an Ethernet pcap of udps.
func pcapOf(t *testing.T, udps []capture.UDP) []byte {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		ip := &layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()}
		udp := &layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}
		if err := udp.SetNetworkLayerForChecksum(ip); err != nil {
			t.Fatal(err)
		}
		buf := gopacket.NewSerializeBuffer()
		eth := &layers.Ethernet{SrcMAC: make([]byte, 6), DstMAC: make([]byte, 6), EthernetType: layers.EthernetTypeIPv4}
		if err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, eth, ip, udp, gopacket.Payload(u.Payload)); err != nil {
			t.Fatal(err)
		}
		ci := gopacket.CaptureInfo{Timestamp: u.At, CaptureLength: len(buf.Bytes()), Length: len(buf.Bytes())}
		if err := w.WritePacket(ci, buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

func topologyIP(t *testing.T, ua string) []byte {
	u, err := topology.G0b().UA(ua)
	if err != nil {
		t.Fatal(err)
	}
	return u.IP.AsSlice()
}

// formalDir lays out a formal run of M01 whose tap of ua-1 was to stay
// idle and holds a datagram of src, or of ua-d, with the lab's verdict v and
// netem on both UAs' taps that dropped drops datagrams after its
// calibration.
func formalDir(t *testing.T, src, v string, drops int) string {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile("../runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.CaptureHealth[0].Expect = "idle"
	// As on an idle tap, no packet came after the BYE.
	r.Captures[0].LastPacketAt = r.CaptureHealth[0].Ready.ConnectAt
	r.CaptureHealth[0].Stop.OK = false
	for i := range r.Directions {
		l := &r.Directions[i].Loss
		for _, res := range []*runjson.LossResult{&l.SenderToRelay, &l.RelayToReceiver, &l.EndToEnd} {
			res.CaptureIncomplete = []runjson.ID{r.Captures[0].ID}
		}
	}
	r.Captures[0].DroppedByInterface = nil
	r.Captures[0].Stderr = "tcpdump: listening on lm-ua-1, link-type EN10MB, snapshot length 262144 bytes\n" +
		"1 packet captured\n1 packet received by filter\n0 packets dropped by kernel\n"
	var out bytes.Buffer
	if err := r.Encode(&out); err != nil {
		t.Fatal(err)
	}
	top, err := json.Marshal(topology.G0b())
	if err != nil {
		t.Fatal(err)
	}
	var reads []tcRead
	for _, tap := range []string{"lm-ua-1", "lm-ua-2"} {
		reads = append(reads, tcRead{Stage: "calibrated", Tap: tap, Qdisc: `[{"kind":"netem",` + formalOptions + `,"packets":250}]`},
			tcRead{Stage: "after-run", Tap: tap, Qdisc: fmt.Sprintf(`[{"kind":"netem",%s,"packets":260,"drops":%d}]`, formalOptions, drops)})
	}
	tc, err := json.Marshal(reads)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"run.json": out.Bytes(), topologyFile: top, "lab/verdict.json": []byte(v),
		"capture/tap-lm-ua-1.pcap": udpPCAP(t, cmp.Or(src, "ua-d")), "g2/relayepoch.json": []byte("{}"),
		"call.json": []byte(`{"caller":"ua-a","callee":"ua-b","duration":"20s"}`), tcQdiscFile: tc,
		netemCalibrationFile: []byte(`{"delayMs":150,"jitterMs":70,"taps":[{"tap":"lm-ua-2","ua":"ua-b"},{"tap":"lm-ua-1","ua":"ua-a"}],"accepted":true}`)} {
		writeFile(t, filepath.Join(dir, name), string(body))
	}
	// Each netem tap's capture holds the 10 datagrams netem sent after its
	// calibration.
	oldRead := readCapture
	t.Cleanup(func() { readCapture = oldRead })
	readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
		ua := map[string]string{"tap-lm-ua-1.pcap": "ua-a", "tap-lm-ua-2.pcap": "ua-b"}[filepath.Base(p)]
		var udps []capture.UDP
		for range 10 {
			udps = append(udps, capture.UDP{Src: netip.MustParseAddrPort("10.77.0.12:20000"), Dst: netip.AddrPortFrom(netip.AddrFrom4([4]byte(topologyIP(t, ua))), 4000)})
		}
		return udps, capture.Stats{}, nil
	}
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(in offline.Input) (offline.Result, error) {
		return offline.Result{Seen: seen(m01Kinds...)}, analysis.Write(in.Dir, analysis.Analysis{RunID: string(r.RunID)})
	}
	callTap(t, dir, 20*time.Second, 20*time.Second)
	return dir
}

// callTap has cp's tap in dir show a call of ua-a and one of ua-c, which
// last a and c from their ACK and have no BYE if that is 0, and lists the
// files again.
func callTap(t *testing.T, dir string, a, c time.Duration) {
	t.Helper()
	top := topology.G0b()
	kam, start := netip.AddrPortFrom(top.Kamailio.IP, top.SIPPort), time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	var udps []capture.UDP
	for ua, d := range map[string]time.Duration{"ua-a": a, "ua-c": c} {
		add := func(after time.Duration, line, cseq string, from, to netip.AddrPort) {
			udps = append(udps, capture.UDP{At: start.Add(after), Src: from, Dst: to,
				Payload: fmt.Appendf(nil, "%s\r\nFrom: <sip:%s@x>;tag=f\r\nTo: <sip:x@x>;tag=t\r\nCall-ID: %s\r\nCSeq: %s\r\nContent-Length: 0\r\n\r\n", line, ua, ua, cseq)})
		}
		sip := func(name string) netip.AddrPort {
			return netip.AddrPortFrom(netip.AddrFrom4([4]byte(topologyIP(t, name))), top.SIPPort)
		}
		add(0, "INVITE sip:x@x SIP/2.0", "1 INVITE", sip(ua), kam)
		add(0, "SIP/2.0 200 OK", "1 INVITE", kam, sip(ua))
		for _, callee := range []string{"ua-b", "ua-d"} {
			add(0, "ACK sip:x@x SIP/2.0", "1 ACK", kam, sip(callee))
		}
		if d > 0 {
			add(d, "BYE sip:x@x SIP/2.0", "2 BYE", sip(ua), kam)
		}
	}
	tap := filepath.Join(dir, "capture", "tap-lm-cp.pcap")
	writeFile(t, tap, "")
	pcaptest.WriteUDP(t, tap, udps)
	relist(t, dir)
}

// relist has the run.json in dir list its files as they are, and writes
// those that dir lacks.
func relist(t *testing.T, dir string) {
	t.Helper()
	r := readRun(t, dir)
	for i, f := range r.Files {
		name := filepath.Join(dir, string(f.Path))
		if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
			writeFile(t, name, string(f.ID))
		}
		sum, n, err := g0a.HashFile(name)
		if err != nil {
			t.Fatal(err)
		}
		r.Files[i].SHA256, r.Files[i].Bytes = runjson.SHA256(sum), n
	}
	writeRun(t, dir, r)
}

// m01Kinds are the kinds the analyzer judges in a run of M01.
var m01Kinds = []judge.Kind{judge.SDP, judge.Packets, judge.RTCP, judge.RecordingLength, judge.WAVAnchors, judge.Pass, judge.OwnFrequency, judge.Crosstalk, judge.NoTranscoding}

// seen holds a judgment of each of kinds for both directions of the call.
func seen(kinds ...judge.Kind) baseline.Seen {
	var s baseline.Seen
	for _, k := range kinds {
		for _, d := range [][2]string{{"ua-a", "ua-b"}, {"ua-b", "ua-a"}} {
			s.Judgments = append(s.Judgments, judge.Judgment{ID: string(k) + "-" + d[0], Kind: k, Result: "holds",
				Direction: judge.Direction{CallID: "e2f3a4@ua-a", From: d[0], To: d[1]}, Evidence: []string{"tap-lm-ua-1", "ua-a-wav"},
				EvidenceFrom: time.Date(2026, 12, 10, 8, 0, 5, 0, time.UTC), EvidenceTo: time.Date(2026, 12, 10, 8, 1, 55, 0, time.UTC)})
		}
	}
	return s
}

// A run of M01 without one of the kinds that M01 must be judged on is
// INVALID and names the kind.
func TestJudgeFormalMissing(t *testing.T) {
	drained := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	for _, k := range m01Kinds {
		dir := formalDir(t, "", "{}", 0)
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			left := slices.DeleteFunc(slices.Clone(m01Kinds), func(o judge.Kind) bool { return o == k })
			return offline.Result{Seen: seen(left...)}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained}, files, nil)
		if err != nil || r.Verdict.Value != "INVALID" || len(r.Verdict.Reasons) != 1 || !strings.Contains(string(r.Verdict.Reasons[0]), string(k)) {
			t.Errorf("without %s: verdict %+v, %v; want INVALID that names it", k, r.Verdict, err)
		}
	}
}

func TestJudgeFormal(t *testing.T) {
	drained := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	failed := drained
	from, to := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 8, 3, 0, 0, time.UTC)
	failed.Result, failed.Reasons, failed.EvidenceFrom, failed.EvidenceTo = "fail", []runjson.Reason{"content/path-drained: quarantined"}, &from, &to
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	for _, tc := range []struct {
		name, src, lab string
		drops          int
		path           runjson.Judgment
		want           runjson.VerdictValue
		reason         string
	}{
		{"holds", "", "{}", 0, drained, "PASS", ""},
		{"netem dropped", "", "{}", 1, drained, "INVALID", "execution/netem: lm-ua-2: netem sent 10 datagrams after the calibration, dropped 1"},
		{"idle tap carried ua-a", "ua-a", "{}", 0, drained, "FAIL", "content/path-idle: tap-lm-ua-1 saw 1 datagrams of the call's UAs; the first at 2026-12-10T08:00:03Z"},
		{"another host on the idle tap", "ua-c", "{}", 0, drained, "PASS", ""},
		{"path check failed", "", "{}", 0, failed, "FAIL", "content/path-drained: quarantined"},
		{"lab part failed", "", `{"parts": [{"name": "cleanup", "ok": false, "reasons": ["the lab did not revert"]}]}`, 0, drained, "INVALID", "cleanup part"},
	} {
		dir := formalDir(t, tc.src, tc.lab, tc.drops)
		r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{tc.path}, files, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		v := r.Verdict
		if v.Value != tc.want || tc.reason != "" && (len(v.Reasons) == 0 || !strings.Contains(string(v.Reasons[0]), tc.reason)) {
			t.Errorf("%s: verdict %+v, want %s with %q", tc.name, *v, tc.want, tc.reason)
		}
		b, err := os.ReadFile(filepath.Join(dir, "run.json"))
		if err != nil || !bytes.Contains(b, []byte(`"path-idle-ua-1"`)) {
			t.Errorf("%s: run.json has no path-idle-ua-1 judgment: %v", tc.name, err)
		}
	}
}

// A baseline run is not judged, and one that did not start keeps its verdict.
func TestJudgeFormalNotJudged(t *testing.T) {
	b, err := os.ReadFile("../runjson/testdata/g0b-not-started.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "run.json"), string(b))
	r := readRun(t, dir)
	r.Purpose, r.Environment, r.Role, r.Series, r.PlanSHA256 = "formal", "lab", "formal", 1, runjson.SHA256(strings.Repeat("a", 64))
	r.Outcome, r.Verdict = nil, unjudged(r.NotStarted)
	writeRun(t, dir, r)
	if r, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil); err != nil || r.Verdict == nil || r.Verdict.Value != "BLOCKED" {
		t.Errorf("a run that did not start: %+v, %v; want its verdict BLOCKED", r.Verdict, err)
	}
	if b, err = os.ReadFile("../runjson/testdata/g0b-baseline.json"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "run.json"), string(b))
	if _, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "is not a formal run") {
		t.Errorf("a baseline run: %v, want it refused", err)
	}
}

// An idle tap is not judged without the topology with Kamailio's pick or
// without its pcap. A datagram to a UA of the call fails it as one from
// the UA does.
func TestIdleJudgmentsRead(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	r := readRun(t, dir)
	uaA := netip.AddrPortFrom(netip.AddrFrom4([4]byte(topologyIP(t, "ua-a"))), 4000)
	tap := pcapOf(t, []capture.UDP{{At: time.Unix(1, 0), Src: netip.MustParseAddrPort("10.77.0.11:20000"), Dst: uaA, Payload: []byte("rtp")}})
	writeFile(t, filepath.Join(dir, "capture/tap-lm-ua-1.pcap"), string(tap))
	if js, err := idleJudgments(dir, r); err != nil || len(js) != 1 || js[0].Result != "fail" {
		t.Errorf("a datagram to ua-a: %+v, %v; want fail", js, err)
	}
	noPCAP := r
	noPCAP.Files = nil
	if _, err := idleJudgments(dir, noPCAP); err == nil || !strings.Contains(err.Error(), "has no pcap") {
		t.Errorf("no pcap: %v, want it refused", err)
	}
	if err := os.Remove(filepath.Join(dir, topologyFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := idleJudgments(dir, r); err == nil || !strings.Contains(err.Error(), "the topology of Kamailio's pick") {
		t.Errorf("no topology.json: %v, want it refused", err)
	}
}

// A run with a file that is not as run.json lists it is INVALID, also when
// it is judged again, and still fails on its content.
func TestJudgeFormalFiles(t *testing.T) {
	held := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	from, to := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 8, 3, 0, 0, time.UTC)
	failed := held
	failed.Result, failed.Reasons, failed.EvidenceFrom, failed.EvidenceTo = "fail", []runjson.Reason{"content/path-drained: quarantined"}, &from, &to
	for _, tc := range []struct {
		name   string
		change func(file string) error
		want   string
	}{
		{"ua-a/out/rec.wav", func(file string) error { return os.WriteFile(file, []byte("ua-b-wav"), 0o600) }, "ua-a/out/rec.wav has SHA-256 "},
		{"capture/tap-lm-ua-1.stderr", os.Remove, "open ./capture/tap-lm-ua-1.stderr: "},
		{"g2/relayepoch.json", func(file string) error { return os.WriteFile(file, []byte("[]"), 0o600) }, "g2/relayepoch.json has SHA-256 "},
	} {
		dir := formalDir(t, "", "{}", 0)
		judge := func(path runjson.Judgment) runjson.Run {
			sum, n, err := g0a.HashFile(filepath.Join(dir, "g2", "relayepoch.json"))
			if err != nil {
				t.Fatal(err)
			}
			files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json", SHA256: runjson.SHA256(sum), Bytes: n}}
			r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{path}, files, nil)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			return r
		}
		if v := judge(held).Verdict; v.Value != "PASS" {
			t.Fatalf("%s as listed: verdict %+v, want PASS", tc.name, *v)
		}
		if err := tc.change(filepath.Join(dir, tc.name)); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			v := judge(held).Verdict
			if v.Value != "INVALID" || len(v.Reasons) != 1 || !strings.HasPrefix(string(v.Reasons[0]), "observation-requirement/file-sha256: "+tc.want) {
				t.Errorf("%s changed: verdict %+v, want INVALID with %q", tc.name, *v, tc.want)
			}
		}
		r := judge(failed)
		if why, err := Environment(dir, r); r.Verdict.Value != "FAIL" || err != nil || !strings.Contains(fmt.Sprint(why), tc.want) {
			t.Errorf("%s changed, not drained: verdict %+v, Environment() = %q, %v; want FAIL and %q", tc.name, *r.Verdict, why, err, tc.want)
		}
	}
}

// A run whose call was cut short is INVALID, unless the call fails.
func TestJudgeFormalCut(t *testing.T) {
	const long = 20 * time.Second
	held := runjson.Judgment{ID: "path-offered", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	for _, tc := range []struct {
		a, c   time.Duration
		failed bool
		want   runjson.VerdictValue
		reason string
	}{
		{long, 0, false, "PASS", ""},
		{long - callSlack, 0, false, "PASS", ""},
		{long - callSlack - time.Millisecond, long, false, "INVALID", "execution/call-length: the call from ua-a to ua-b lasted 18.999s of 20s"},
		{6 * time.Second, long, false, "INVALID", "execution/call-length: the call from ua-a to ua-b lasted 6s of 20s"},
		{0, long, false, "INVALID", "execution/call-length: tap-lm-cp has no ACK or no BYE of the call from ua-a to ua-b"},
		{6 * time.Second, long, true, "FAIL", "content/packets"},
	} {
		dir := formalDir(t, "", "{}", 0)
		callTap(t, dir, tc.a, tc.c)
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			s := seen(m01Kinds...)
			for i := range s.Judgments {
				if j := &s.Judgments[i]; tc.failed && j.Kind == judge.Packets {
					j.Result, j.Reasons = judge.Fail, []string{"content/packets: x"}
				}
			}
			return offline.Result{Seen: s}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{held}, files, nil)
		if err != nil || r.Verdict.Value != tc.want || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
			t.Errorf("a call of %v, failed %v: verdict %+v, %v; want %s with %q", tc.a, tc.failed, r.Verdict, err, tc.want, tc.reason)
		}
	}
}

// A run whose record run.json refuses still returns its verdict, and one that
// the analyzer fails on returns none, not the one from before.
func TestJudgeFormalNotWritten(t *testing.T) {
	dir := formalDir(t, "ua-a", "{}", 0)
	r, err := JudgeFormal(dir, oracle.Params{}, nil, nil, &runjson.G2{})
	if err == nil || r.Verdict == nil || r.Verdict.Value != "FAIL" {
		t.Errorf("with an empty record: verdict %+v, %v; want FAIL and an error", r.Verdict, err)
	}
	if r, err = JudgeFormal(dir, oracle.Params{}, nil, nil, nil); err != nil || r.Verdict.Value != "FAIL" {
		t.Fatalf("verdict %+v, %v; want FAIL", r.Verdict, err)
	}
	errRead := errors.New("no capture")
	analyzeRun = func(offline.Input) (offline.Result, error) { return offline.Result{}, errRead }
	if r, err = JudgeFormal(dir, oracle.Params{}, nil, nil, nil); !errors.Is(err, errRead) || r.Verdict != nil {
		t.Errorf("not analyzed: verdict %+v, %v; want none and %v", r.Verdict, err, errRead)
	}
	if v := readRun(t, dir).Verdict; v.Value != "FAIL" {
		t.Errorf("run.json of a run that failed before = %+v, want FAIL", v)
	}
	dir = formalDir(t, "", "{}", 0)
	if r, err = JudgeFormal(dir, oracle.Params{}, nil, nil, nil); err != nil || r.Verdict.Value != "PASS" {
		t.Fatalf("verdict %+v, %v; want PASS", r.Verdict, err)
	}
	analyzeRun = func(offline.Input) (offline.Result, error) { return offline.Result{}, errRead }
	if _, err = JudgeFormal(dir, oracle.Params{}, nil, nil, nil); !errors.Is(err, errRead) {
		t.Errorf("JudgeFormal() = %v, want %v", err, errRead)
	}
	if v := readRun(t, dir).Verdict; v.Value != "INVALID" {
		t.Errorf("run.json of a run that passed before = %+v, want INVALID", v)
	}
}

// A run that failed for its content still says that its netem did not hold
// or that a part of the lab's verdict failed.
func TestEnvironment(t *testing.T) {
	from, to := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 8, 3, 0, 0, time.UTC)
	failed := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "fail", Reasons: []runjson.Reason{"content/path-drained: quarantined"},
		EvidenceFrom: &from, EvidenceTo: &to}
	for _, tc := range []struct {
		lab   string
		drops int
		want  string
	}{
		{"{}", 0, "[]"},
		{"{}", 1, "[execution/netem: lm-ua-2: netem sent 10 datagrams after the calibration, dropped 1"},
		{`{"parts": [{"name": "cleanup", "ok": false, "reasons": ["the lab did not revert"]}]}`, 0, "[execution/premise: cleanup part"},
	} {
		dir := formalDir(t, "", tc.lab, tc.drops)
		r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{failed}, nil, nil)
		if err != nil || r.Verdict.Value != "FAIL" {
			t.Fatalf("JudgeFormal() = %+v, %v; want FAIL", r.Verdict, err)
		}
		if why, err := Environment(dir, r); err != nil || !strings.HasPrefix(fmt.Sprint(why), tc.want) {
			t.Errorf("lab verdict %s, %d datagrams dropped: Environment() = %q, %v; want %q", tc.lab, tc.drops, why, err, tc.want)
		}
	}
}

// Of two datagrams of ua-a on an idle tap the reason has the earlier's time.
func TestIdleJudgmentsFirst(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	u := capture.UDP{At: time.Date(2026, 12, 10, 8, 0, 3, 0, time.UTC), Dst: netip.MustParseAddrPort("10.77.0.11:20000"), Payload: []byte("rtp"),
		Src: netip.AddrPortFrom(netip.AddrFrom4([4]byte(topologyIP(t, "ua-a"))), 4000)}
	later := u
	later.At = u.At.Add(time.Second)
	writeFile(t, filepath.Join(dir, "capture/tap-lm-ua-1.pcap"), string(pcapOf(t, []capture.UDP{u, later})))
	js, err := idleJudgments(dir, readRun(t, dir))
	if err != nil || len(js) != 1 || !strings.HasSuffix(string(js[0].Reasons[0]), "saw 2 datagrams of the call's UAs; the first at 2026-12-10T08:00:03Z") {
		t.Errorf("%+v, %v; want 2 datagrams from 08:00:03 on", js, err)
	}
}

// An idle tap that may have missed a datagram does not show that the
// call went by the other relay.
func TestJudgeFormalIdleTap(t *testing.T) {
	whole := string(udpPCAP(t, "ua-d"))
	// The first record without the last byte of its payload. Its frame is
	// padded to 60 bytes.
	const n = 14 + 20 + 8 + len("rtp") - 1
	short := []byte(whole[:24+16+n])
	short[24+8] = byte(n)
	fragment := whole[:24+16+14+6] + "\x20" + whole[24+16+14+7:] // more fragments
	stderr := func(from, to string) func(*runjson.Run) {
		return func(r *runjson.Run) {
			r.Captures[0].Stderr = runjson.Text(strings.ReplaceAll(string(r.Captures[0].Stderr), from, to))
		}
	}
	asIs := func(*runjson.Run) {}
	for _, tc := range []struct {
		name, pcap string
		edit       func(*runjson.Run)
		want       string
	}{
		{"empty", string(udpPCAP(t, "")), asIs, "is empty"},
		{"no pcap header", "", asIs, "cannot be read"},
		{"cut inside its record", whole[:len(whole)-1], asIs, "is empty"},
		{"a frame cut short", string(short), asIs, "cut short"},
		{"cut after its record", whole + "\x00", asIs, "ends inside a record"},
		{"a frame lost", whole, stderr("1 packet ", "2 packets "), "holds 1 frames of the 2 tcpdump captured"},
		{"a fragment without the rest", fragment, asIs, "fragments not put together"},
		{"no counts", whole, stderr("1 packet captured\n", ""), "no usable packet counts"},
		{"started with the call", whole, func(r *runjson.Run) { r.Captures[0].Start = r.CaptureHealth[0].Ready.CallStartAt }, "did not run from before the call"},
		{"stopped before the BYE", whole, func(r *runjson.Run) { r.Captures[0].Stop.At = r.CaptureHealth[0].Ready.ConnectAt }, "did not run until the BYE"},
		{"tcpdump failed", whole, func(r *runjson.Run) { r.Captures[0].Stop.ExitCode = 1 }, "did not run until the BYE"},
		{"drops", whole, func(r *runjson.Run) { r.CaptureHealth[0].Drops.OK = false }, "dropped packets"},
		{"lost", whole, func(r *runjson.Run) {
			r.Captures[0].Lost, r.CaptureHealth[0].Drops.OK = "has 1 frames cut short", false
		}, "has 1 frames cut short"},
	} {
		dir := formalDir(t, "", "{}", 0)
		writeFile(t, filepath.Join(dir, "capture/tap-lm-ua-1.pcap"), tc.pcap)
		b, err := os.ReadFile(filepath.Join(dir, "run.json"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := runjson.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		tc.edit(&r)
		js, err := idleJudgments(dir, r)
		if err != nil || len(js) != 1 || js[0].Result != "void" || !strings.Contains(string(js[0].Reasons[0]), tc.want) {
			t.Errorf("%s: %+v, %v; want void, %s", tc.name, js, err, tc.want)
		}
	}
}

// framesTo is an Ethernet pcap of an ARP frame from src to each of dsts at at.
func framesTo(t *testing.T, at time.Time, src string, dsts ...string) string {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, dst := range dsts {
		to, err := net.ParseMAC(dst)
		from, ferr := net.ParseMAC(src)
		if err != nil || ferr != nil {
			t.Fatal(err, ferr)
		}
		frame := slices.Concat(to, from, []byte{0x08, 0x06}, make([]byte, 28))
		if err := w.WritePacket(gopacket.CaptureInfo{Timestamp: at, CaptureLength: len(frame), Length: len(frame)}, frame); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

// emptyTap edits dir, a formalDir, so that its idle tap, of ua-1, saw no
// frame and the bridge capture holds the n frames of pcap.
func emptyTap(t *testing.T, dir, pcap string, n int) runjson.Run {
	t.Helper()
	r := readRun(t, dir)
	stderr := func(n int) runjson.Text {
		return runjson.Text(fmt.Sprintf("tcpdump: listening on lab, link-type EN10MB, snapshot length 262144 bytes\n"+
			"%d packets captured\n%d packets received by filter\n0 packets dropped by kernel\n", n, n))
	}
	bridge, health := r.Captures[0], r.CaptureHealth[0]
	bridge.ID, bridge.Interface, bridge.PCAP, bridge.Stderr = "bridge", "lab-media", "bridge-pcap", stderr(n)
	health.Capture, health.Expect, health.Stop.OK = "bridge", "", true
	r.Captures[0].Stderr = stderr(0)
	r.Captures, r.CaptureHealth = append(r.Captures, bridge), append(r.CaptureHealth, health)
	f := r.Files[slices.IndexFunc(r.Files, func(f runjson.File) bool { return f.ID == r.Captures[0].PCAP })]
	f.ID, f.Path = "bridge-pcap", "capture/bridge.pcap"
	r.Files = append(r.Files, f)
	writeFile(t, filepath.Join(dir, "capture/tap-lm-ua-1.pcap"), framesTo(t, time.Time{}, ""))
	writeFile(t, filepath.Join(dir, "capture/bridge.pcap"), pcap)
	return r
}

// An empty idle tap holds only when the bridge capture shows that no frame
// was due on it while it ran.
func TestIdleJudgmentsEmptyTap(t *testing.T) {
	const broadcast, multicast = "ff:ff:ff:ff:ff:ff", "33:33:00:00:00:16"
	const ua1, ua2, worker = "52:54:00:4d:00:15", "52:54:00:4d:00:16", "52:54:00:4d:00:0b"
	at := time.Date(2026, 12, 10, 8, 1, 0, 0, time.UTC)
	other := framesTo(t, at, worker, ua2)
	asIs := func(*runjson.Run) {}
	gap := []runjson.Gap{{From: at, To: at.Add(10 * time.Second)}}
	for _, tc := range []struct {
		name, bridge string
		n            int
		edit         func(*runjson.Run)
		want         string // the reason of a void
	}{
		{"unicast to another VM", other, 1, asIs, ""},
		{"broadcast before the tap", framesTo(t, at.Add(-time.Minute), worker, broadcast), 1, asIs, ""},
		{"broadcast after the tap", framesTo(t, at.Add(time.Minute+700*time.Millisecond), worker, broadcast), 1, asIs, ""},
		{"broadcast", framesTo(t, at, worker, ua2, broadcast), 2, asIs, "is empty, but the bridge carried a frame from 52:54:00:4d:00:0b to ff:ff:ff:ff:ff:ff at 2026-12-10T08:01:00Z"},
		{"multicast", framesTo(t, at, worker, ua2, multicast), 2, asIs, "is empty, but the bridge carried a frame from 52:54:00:4d:00:0b to 33:33:00:00:00:16"},
		{"unicast to the VM", framesTo(t, at, worker, ua2, ua1), 2, asIs, "is empty, but the bridge carried a frame from 52:54:00:4d:00:0b to 52:54:00:4d:00:15"},
		{"unicast from the VM", framesTo(t, at, ua1, worker), 1, asIs, "is empty, but the bridge carried a frame from 52:54:00:4d:00:15 to 52:54:00:4d:00:0b"},
		{"no bridge capture", other, 1, func(r *runjson.Run) { r.Captures = r.Captures[:1] }, "no bridge capture"},
		{"no bridge pcap", other, 1, func(r *runjson.Run) { r.Files = r.Files[:len(r.Files)-1] }, "no bridge capture"},
		{"no bridge health", other, 1, func(r *runjson.Run) { r.CaptureHealth = r.CaptureHealth[:1] }, "no bridge capture"},
		{"bridge pcap without a header", "", 1, asIs, "the bridge capture cannot be read"},
		{"bridge pcap cut", other[:len(other)-1], 1, asIs, "the bridge capture cannot be read"},
		{"bridge pcap empty", framesTo(t, at, worker), 1, asIs, "the bridge capture is empty"},
		{"bridge without a frame", framesTo(t, at, worker), 0, asIs, "is empty and so is the bridge capture"},
		{"bridge frame lost", other, 2, asIs, "the bridge capture holds 1 frames of the 2"},
		{"bridge drops", other, 1, func(r *runjson.Run) { r.CaptureHealth[1].Drops.OK = false }, "the bridge capture dropped packets"},
		{"bridge started with the call", other, 1, func(r *runjson.Run) { r.Captures[1].Start = r.CaptureHealth[1].Ready.CallStartAt }, "the bridge capture did not run from before the call"},
		{"bridge stopped before the BYE", other, 1, func(r *runjson.Run) { r.Captures[1].Stop.At = r.CaptureHealth[1].Ready.ConnectAt }, "the bridge capture did not run until the BYE"},
		{"bridge not ready", other, 1, func(r *runjson.Run) { r.CaptureHealth[1].Ready.OK = false }, "the bridge capture is not whole"},
		{"bridge stop not ok", other, 1, func(r *runjson.Run) { r.CaptureHealth[1].Stop.OK = false }, "the bridge capture is not whole"},
		{"bridge gap", other, 1, func(r *runjson.Run) { r.CaptureHealth[1].Continuity.Gaps = gap }, "the bridge capture is not whole"},
	} {
		dir := formalDir(t, "", "{}", 0)
		r := emptyTap(t, dir, tc.bridge, tc.n)
		tc.edit(&r)
		js, err := idleJudgments(dir, r)
		if err != nil || len(js) != 1 {
			t.Fatalf("%s: %+v, %v; want one judgment", tc.name, js, err)
		}
		j := js[0]
		if tc.want == "" && (j.Result != "holds" || !slices.Contains(j.Evidence, "bridge")) {
			t.Errorf("%s: %+v; want holds by the bridge", tc.name, j)
		}
		if tc.want != "" && (j.Result != "void" || !strings.Contains(string(j.Reasons[0]), tc.want)) {
			t.Errorf("%s: %+v; want void, %s", tc.name, j, tc.want)
		}
	}
	dir := formalDir(t, "", "{}", 0)
	r := emptyTap(t, dir, other, 1)
	writeFile(t, filepath.Join(dir, "capture/tap-lm-ua-1.pcap"), framesTo(t, at, worker)+"\x00\x00\x00")
	if js, err := idleJudgments(dir, r); err != nil || len(js) != 1 || js[0].Result != "void" {
		t.Errorf("tap cut inside its first record: %+v, %v; want void", js, err)
	}
}

// Every frame the bridge carried to or from a VM during the call is in the
// capture of the VM's tap, or that tap missed some.
func TestTapsLost(t *testing.T) {
	const ua1, ua2, worker = "52:54:00:4d:00:15", "52:54:00:4d:00:16", "52:54:00:4d:00:0b"
	at := time.Date(2026, 12, 10, 8, 1, 0, 0, time.UTC)
	early, late := at.Add(-time.Hour), at.Add(time.Hour)
	for _, tc := range []struct{ name, bridge, tap, want string }{
		{"whole", framesTo(t, at, worker, ua2, ua1), framesTo(t, at, worker, ua1), ""},
		{"more on the tap", framesTo(t, at, worker, ua2), framesTo(t, at, worker, ua1), ""},
		{"one of two alike missing", framesTo(t, at, worker, ua1, ua1), framesTo(t, at, worker, ua1), "tap-lm-ua-1 lacks 1 frames"},
		{"a broadcast missing", framesTo(t, at, worker, ua1, "ff:ff:ff:ff:ff:ff"), framesTo(t, at, worker, ua1), "tap-lm-ua-1 lacks 1 frames"},
		{"from the VM missing", framesTo(t, at, ua1, worker, worker), framesTo(t, at, ua1, ua2), "tap-lm-ua-1 lacks 2 frames"},
		{"missing before the call", framesTo(t, early, worker, ua1), framesTo(t, at, worker), ""},
		{"missing after the BYE", framesTo(t, late, worker, ua1), framesTo(t, at, worker), ""},
		{"no frame on the bridge", framesTo(t, at, worker), framesTo(t, at, worker, ua1), "a tap is not compared with the bridge: its capture has no frame"},
		{"bridge not readable", "", framesTo(t, at, worker, ua1), "a tap is not compared with the bridge"},
		{"tap not readable", framesTo(t, at, worker, ua1), "", "tap-lm-ua-1 is not compared with the bridge"},
	} {
		dir := formalDir(t, "", "{}", 0)
		r := emptyTap(t, dir, tc.bridge, 1)
		writeFile(t, filepath.Join(dir, "capture/tap-lm-ua-1.pcap"), tc.tap)
		for i, f := range r.Files {
			sum, _, err := g0a.HashFile(filepath.Join(dir, string(f.Path)))
			if err != nil {
				t.Fatal(err)
			}
			r.Files[i].SHA256 = runjson.SHA256(sum)
		}
		facts, parts, err := environment(dir, r)
		if err != nil || len(facts) > 0 || (len(parts) > 0) != (tc.want != "") || !strings.Contains(fmt.Sprint(parts), tc.want) {
			t.Errorf("%s: environment() = %q, %q, %v; want %q", tc.name, facts, parts, err, tc.want)
		}
	}
	// worker-c in worker-a's place has a tap too.
	dir := formalDir(t, "", "{}", 0)
	r := emptyTap(t, dir, framesTo(t, at, "52:54:00:4d:00:0d", ua2, ua2), 2)
	r.Captures[0].ID, r.CaptureHealth[0].Capture = "tap-lm-worker-c", "tap-lm-worker-c"
	writeFile(t, filepath.Join(dir, "capture/tap-lm-ua-1.pcap"), framesTo(t, at, "52:54:00:4d:00:0d", ua2))
	writeFile(t, filepath.Join(dir, "capture/tap-lm-worker-c.pcap"), "")
	if got := tapsLost(dir, r); !strings.Contains(fmt.Sprint(got), "tap-lm-worker-c lacks 1 frames") {
		t.Errorf("tapsLost() with worker-c's tap = %q, want it to lack 1 frame", got)
	}
	dir = formalDir(t, "", "{}", 0)
	if _, parts, err := environment(dir, readRun(t, dir)); err != nil || len(parts) > 0 {
		t.Errorf("run without a bridge capture: environment() = %q, %v; want no reason", parts, err)
	}
}

// Only a capture on a relay VM may be ready without the call's packets.
func TestExpectChecks(t *testing.T) {
	for _, tc := range []struct{ host, iface, expect, filter, want string }{
		{"worker-a", "lo", "ng-backend", "tcp port 26001", ""},
		{"worker-a", "any", "relay-vm", "udp", ""},
		{"worker-a", "any", "relay-vm", "", ""},
		{"lab-host", "lm-ua-1", "", "udp", ""},
		{"lab-host", "lm-ua-1", "relay-vm", "udp", "tap-lm-ua-1 expects relay-vm, but is not a capture of a VM's any"},
		{"lab-host", "lm-ua-1", "ng-backend", "", "tap-lm-ua-1 expects ng-backend, but is not a capture of a VM's lo"},
		{"lab-host", "any", "relay-vm", "udp", "expects relay-vm"},
		{"worker-a", "any", "ng-backend", "udp", "expects ng-backend"},
		{"worker-a", "lo", "relay-vm", "udp", "expects relay-vm"},
	} {
		dir := formalDir(t, "", "{}", 0)
		r := readRun(t, dir)
		c, h := &r.Captures[0], &r.CaptureHealth[0]
		c.Host, c.Interface, c.Filter, h.Expect = runjson.Name(tc.host), tc.iface, tc.filter, runjson.CaptureExpect(tc.expect)
		_, parts, err := environment(dir, r)
		if err != nil || (len(parts) > 0) != (tc.want != "") || !strings.Contains(fmt.Sprint(parts), tc.want) {
			t.Errorf("%+v: environment() = %q, %v; want %q", tc, parts, err, tc.want)
		}
	}
}

// In X01's variant second ua-d answers the call to ua-b.
func TestIdleJudgmentsFork(t *testing.T) {
	dir := formalDir(t, "ua-d", "{}", 0)
	for variant, want := range map[runjson.Variant]runjson.JudgmentResult{"first": "holds", "second": "fail"} {
		b, err := os.ReadFile(filepath.Join(dir, "run.json"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := runjson.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		r.CaseID, r.Variant = "X01", variant
		if js, err := idleJudgments(dir, r); err != nil || len(js) != 1 || js[0].Result != want {
			t.Errorf("X01 %s, ua-d on the idle tap: %+v, %v; want %s", variant, js, err, want)
		}
	}
}

// TestJudgeFormalStealWindow judges a formal run with a steal window in
// the span of a failed path check, which names it.
func TestJudgeFormalStealWindow(t *testing.T) {
	from, to := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 8, 3, 0, 0, time.UTC)
	failed := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "fail", Reasons: []runjson.Reason{"content/path-drained: quarantined"},
		Evidence: []runjson.ID{"g2-relayepoch"}, EvidenceFrom: &from, EvidenceTo: &to}
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	dir := formalDir(t, "", "{}", 0)
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.Judgments = nil
	r.Lab.Maintenance = []runjson.Maintenance{{ID: "steal-1", From: from.Add(time.Minute), To: from.Add(61 * time.Second), Source: "steal-time",
		Record: "steal-lab-host", Detail: "steal over 0.10 of the lab host's CPU time between samples about 1 s apart"}}
	var out bytes.Buffer
	if err := r.Encode(&out); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "run.json"), out.String())
	r, err = JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{failed}, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	if j := r.Judgments[len(r.Judgments)-1]; !slices.Equal(j.MaintenanceWindows, []runjson.ID{"steal-1"}) {
		t.Errorf("%s: maintenance windows %v, want [steal-1]", j.ID, j.MaintenanceWindows)
	}
}

// path judge -formal may judge a run again.
func TestJudgeFormalTwice(t *testing.T) {
	drained := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	dir := formalDir(t, "", "{}", 0)
	for i := range 2 {
		if _, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained}, files, nil); err != nil {
			t.Errorf("judgment %d: %v", i+1, err)
		}
	}
}

// A formal M01 run whose call had no RTCP from the relay to ua-b fails,
// or is INVALID when the capture lost packets, and so is the M02 run made
// from it.
func TestJudgeFormalRTCPMissing(t *testing.T) {
	for _, tc := range []struct {
		health evidence.Health
		want   runjson.VerdictValue
		reason runjson.Reason
	}{
		{evidence.Health{ReadyOK: true, StopOK: true, DropsOK: true}, "FAIL", "content/rtcp-missing: tap-lm-ua-1: no RTCP from 10.77.0.11 to 10.77.0.22"},
		{evidence.Health{ReadyOK: true, StopOK: true, Reasons: []string{"observation-requirement/capture-drops: 1 dropped"}}, "INVALID", "observation-requirement/capture-drops: 1 dropped"},
	} {
		dir := formalDir(t, "", "{}", 0)
		addRTCPLegs(tc.health)
		m01, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		m02, err := g2.M02(m01)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range []runjson.Run{m01, m02} {
			if r.Verdict.Value != tc.want || !slices.Equal(r.Verdict.Reasons, []runjson.Reason{tc.reason}) {
				t.Errorf("%s: verdict %+v, want %s with %q", r.CaseID, *r.Verdict, tc.want, tc.reason)
			}
		}
	}
}

// addRTCPLegs has analyzeRun add RTCPLegs' judgments of a call without
// RTCP from the relay to ua-b, at a capture point of health h.
func addRTCPLegs(h evidence.Health) {
	analyze := analyzeRun
	analyzeRun = func(in offline.Input) (offline.Result, error) {
		a, b, relay := netip.MustParseAddr("10.77.0.21"), netip.MustParseAddr("10.77.0.22"), netip.MustParseAddr("10.77.0.11")
		party := func(ip netip.Addr) judge.Endpoint { return judge.Endpoint{RTP: netip.AddrPortFrom(ip, 4000)} }
		var rtcp []capture.UDP
		for _, l := range [][2]netip.Addr{{a, relay}, {relay, a}, {b, relay}} {
			rtcp = append(rtcp, capture.UDP{Src: netip.AddrPortFrom(l[0], 4001), Dst: netip.AddrPortFrom(l[1], 4001)})
		}
		from := time.Date(2026, 12, 10, 8, 0, 5, 0, time.UTC)
		js := judge.RTCPLegs(judge.Direction{CallID: "e2f3a4@ua-a", From: "ua-a", To: "ua-b"},
			judge.Legs{Caller: party(a), Callee: party(b), RelayForCaller: party(relay), RelayForCallee: party(relay)},
			[]judge.RTCPPoint{{Point: judge.Point{ID: "tap-lm-ua-1", Health: h,
				Need: judge.Interval{From: from, To: from.Add(110 * time.Second)}}, RTCP: rtcp}})
		for i := range js {
			js[i].ID = fmt.Sprintf("%s-1", js[i].Kind)
		}
		res, err := analyze(in)
		res.Seen.Judgments = append(res.Seen.Judgments, js...)
		return res, err
	}
}

// A run of g2.cfg with path judgments is written only with its G2 record.
func TestJudgeFormalG2(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.Files = append(r.Files, runjson.File{ID: "kamailio-cfg", Kind: "kamailio-cfg", Path: "kamailio/g2.cfg", SHA256: r.Files[0].SHA256, Bytes: r.Files[0].Bytes})
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	drained := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	var files []runjson.File
	for _, id := range []runjson.ID{"g2-relayepoch", "g2-setauthorities", "g2-controlterms"} {
		files = append(files, runjson.File{ID: id, Kind: "api-snapshot", Path: runjson.RelPath("g2/" + string(id) + ".json"),
			SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2})
	}
	if _, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained}, files, nil); err == nil || !strings.Contains(err.Error(), "g2: is required") {
		t.Errorf("JudgeFormal() without a G2 record = %v, want g2 required", err)
	}
	rec := &runjson.G2{WitnessSource: "kamailio",
		ExecutorImage: runjson.PodImage{Ref: "localhost/dra-voip/voip-kamailio-executor:1", Digest: runjson.ImageID("sha256:" + strings.Repeat("7", 64))},
		UAListSHA256:  r.Files[0].SHA256, SetAuthority: "g2-setauthorities", ControlTerm: "g2-controlterms"}
	// Without a countable Kamailio log the record has no counts, the
	// guards' judgment is void and the run INVALID.
	uncounted := *rec
	guards := runjson.Judgment{ID: "path-kamailio-guards", Kind: "path", Result: "void",
		Reasons: []runjson.Reason{"observation-requirement/path-kamailio-guards: no G2-READY line"}}
	if j, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained, guards}, files, &uncounted); err != nil || j.Verdict.Value != "INVALID" || j.G2 == nil {
		t.Errorf("JudgeFormal() with void guards = verdict %+v, g2 %+v, %v; want INVALID with g2", j.Verdict, j.G2, err)
	}
	rec.GuardLines, rec.Replies403 = map[string]int64{"G2-EVIDENCE-SOURCE": 0, "G2-SHARED-ADDRESS": 0, "G2-UNLISTED-DESTINATION": 0}, new(int64(0))
	if _, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained}, files, rec); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "run.json")); err != nil || !bytes.Contains(b, []byte(`"g2-controlterms"`)) {
		t.Errorf("run.json has no G2 record: %v", err)
	}
}

// A run without the record of g2.cfg's SHA-256 and the values that
// Kamailio read back is INVALID, unless a judgment fails.
func TestJudgeFormalNoKamailio(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	drained := runjson.Judgment{ID: "path-drained", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained}, files, nil)
	if err != nil || r.Verdict.Value != "PASS" {
		t.Fatalf("with the record: verdict %+v, %v; want PASS", r.Verdict, err)
	}
	r.Kamailio = nil
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	r, err = JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained}, files, nil)
	if err != nil || r.Verdict.Value != "INVALID" || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), "kamailio-record") {
		t.Errorf("without the record: verdict %+v, %v; want INVALID that names it", r.Verdict, err)
	}
	from, to := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 8, 3, 0, 0, time.UTC)
	drained.Result, drained.Reasons, drained.EvidenceFrom, drained.EvidenceTo = "fail", []runjson.Reason{"content/path-drained: quarantined"}, &from, &to
	r, err = JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{drained}, files, nil)
	if err != nil || r.Verdict.Value != "FAIL" {
		t.Errorf("without the record, not drained: verdict %+v, %v; want FAIL", r.Verdict, err)
	}
	if why, err := Environment(dir, r); err != nil || !strings.Contains(fmt.Sprint(why), "kamailio-record") {
		t.Errorf("without the record, not drained: Environment() = %q, %v; want the record named", why, err)
	}
}

// A run of M01 is INVALID when the analyzer voids the checks of its
// recording, and still fails on a tone that should not be there.
func TestJudgeFormalNoACK(t *testing.T) {
	for _, want := range []runjson.VerdictValue{"INVALID", "FAIL"} {
		dir := formalDir(t, "", "{}", 0)
		name := filepath.Join(dir, "run.json")
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, name, regexp.MustCompile(`"connectAt": "[^"]*"`).ReplaceAllString(string(b), `"connectAt": null`))
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			s := seen(m01Kinds...)
			for i := range s.Judgments {
				j := &s.Judgments[i]
				if slices.Contains([]judge.Kind{judge.Pass, judge.OwnFrequency, judge.Crosstalk}, j.Kind) {
					j.Result, j.Reasons = judge.Void, []string{judge.ObservationInput.Reason("no ACK")}
				}
				if want == "FAIL" && j.Kind == judge.OwnFrequency {
					j.Result, j.Reasons = judge.Fail, []string{judge.Content(j.Kind).Reason("own tone")}
				}
			}
			return offline.Result{Seen: s}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		if r, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil); err != nil || r.Verdict.Value != want {
			t.Errorf("no ACK: %+v, %v; want %s", r.Verdict, err, want)
		}
	}
}

// Only M01 fails for a leg without RTCP. It is INVALID when a tap's packet
// check is void, and still fails on a wrong packet at another tap.
func TestJudgeFormalM01RTCP(t *testing.T) {
	one := func(id string, k judge.Kind, res judge.Result, why string) judge.Judgment {
		j := seen(k).Judgments[0]
		j.ID, j.Result, j.Reasons = id, res, []string{why}
		return j
	}
	missing := one("rtcp-missing", judge.RTCP, judge.Fail, judge.ContentRTCPMissing.Reason("no RTCP from ua-a"))
	drops := one("packets-drops", judge.Packets, judge.Void, judge.ObservationCaptureDrops.Reason("tap-lm-ua-1: not ok in run.json"))
	wrong := one("packets-wrong", judge.Packets, judge.Fail, judge.Content(judge.Packets).Reason("1 direct between the UAs"))
	for _, tc := range []struct {
		name string
		js   []judge.Judgment
		want runjson.VerdictValue
	}{
		{"no RTCP on a leg", []judge.Judgment{missing}, "FAIL"},
		{"a tap with drops", []judge.Judgment{drops}, "INVALID"},
		{"a tap with drops and a wrong packet at another", []judge.Judgment{drops, wrong}, "FAIL"},
	} {
		dir := formalDir(t, "", "{}", 0)
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			s := seen(m01Kinds...)
			s.Judgments = append(s.Judgments, tc.js...)
			return offline.Result{Seen: s}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		if r, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil); err != nil || r.Verdict.Value != tc.want {
			t.Errorf("M01, %s: %+v, %v; want %s", tc.name, r.Verdict, err, tc.want)
		}
	}
}

// A failed judgment of the path fails, but for one of the inventory or of
// an idle tap.
func TestPremises(t *testing.T) {
	for _, tc := range []struct {
		failed []string
		want   string // the results of failed
	}{
		{[]string{"path-in-block-ua-a", "path-in-block-ua-b", "path-drained", "path-quarantined", "path-kamailio-guards"}, "fail fail fail fail fail"},
		{[]string{"path-offered", "path-drained"}, "fail fail"},
		{[]string{"path-offered-keys", "path-relay-log"}, "fail fail"},
		{[]string{"path-idle-ua-1", "path-drawn", "path-quarantined"}, "void void fail"},
	} {
		js := []runjson.Judgment{{ID: "path-evidence", Kind: "path", Result: "holds"}}
		for _, id := range tc.failed {
			js = append(js, runjson.Judgment{ID: runjson.ID(id), Kind: "path", Result: "fail", Reasons: []runjson.Reason{"content/x: y"}})
		}
		var got []string
		for _, j := range premises(js) {
			got = append(got, string(j.Result))
		}
		if s := strings.Join(got, " "); s != "holds "+tc.want {
			t.Errorf("%v failed: %s, want holds %s", tc.failed, s, tc.want)
		}
	}
}

// M20 passes when G0's oracle finds no audio that did not come through
// the relay, and fails when it finds some or when the path does. It is
// INVALID when the injection was not observed or an idle tap saw the call,
// unless something fails too, or when stop-relay has no record of its
// second call.
func TestJudgeFormalM20(t *testing.T) {
	from, to := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 8, 3, 0, 0, time.UTC)
	path := func(result runjson.JudgmentResult, ids ...runjson.ID) []runjson.Judgment {
		var js []runjson.Judgment
		for _, id := range ids {
			j := runjson.Judgment{ID: id, Kind: "path", Result: result, Evidence: []runjson.ID{"g2-relayepoch"}, EvidenceFrom: &from, EvidenceTo: &to}
			switch result {
			case "fail":
				j.Reasons = []runjson.Reason{runjson.Reason("content/" + id + ": wrong")}
			case "void":
				j.Reasons = []runjson.Reason{runjson.Reason("observation-requirement/" + id + ": cut")}
			}
			js = append(js, j)
		}
		return js
	}
	offered, other, fault := path("holds", "path-offered"), path("fail", "path-offered"), path("fail", "path-quarantined")
	unseen := path("void", "path-in-block-ua-a", "path-in-block-ua-b", "path-offered", "path-offered-keys", "path-relay-log")
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	kinds := []judge.Kind{judge.SDP, judge.Packets, judge.RTCP, judge.RecordingLength, judge.WAVAnchors, judge.NegativeArrival, judge.NegativeAudio, judge.SenderEvidence, judge.NoTranscoding}
	for _, tc := range []struct {
		name   string
		stop   bool       // stop-relay, not port-block
		kind   judge.Kind // its judgments are result, for reason; none if empty
		result judge.Result
		reason string
		idle   string // the UA on the idle tap
		path   []runjson.Judgment
		want   runjson.VerdictValue
	}{
		{"holds", false, "", "", "", "", offered, "PASS"},
		{"no RTCP on a leg", false, judge.RTCP, judge.Fail, judge.ContentRTCPMissing.Reason("no RTCP from ua-a"), "", offered, "PASS"},
		{"a wrong RTCP", false, judge.RTCP, judge.Fail, "content/rtcp-ssrc: x", "", offered, "FAIL"},
		{"audio in the window", false, judge.NegativeAudio, judge.Fail, "content/negative-audio: heard", "", offered, "FAIL"},
		{"injection not observed", false, judge.NegativeArrival, judge.InjectionInvalid, judge.ObservationInjectionEvent.Reason("the injection was not observed"), "", offered, "INVALID"},
		{"no injection in run.json", false, judge.NegativeArrival, "", "", "", offered, "INVALID"},
		{"offered to no gate", false, "", "", "", "", other, "FAIL"},
		{"offered with other keys", false, "", "", "", "", path("fail", "path-offered-keys"), "FAIL"},
		{"in another relay's log", false, "", "", "", "", path("fail", "path-relay-log"), "FAIL"},
		{"the path of the call unseen", false, "", "", "", "", unseen, "INVALID"},
		{"the path of the call unseen, the block not quarantined", false, "", "", "", "", slices.Concat(unseen, fault), "FAIL"},
		{"a fixed inventory", false, "", "", "", "", path("fail", "path-drawn"), "INVALID"},
		{"offered to no gate, audio in the window", false, judge.NegativeAudio, judge.Fail, "content/negative-audio: heard", "", other, "FAIL"},
		{"the block not quarantined", false, "", "", "", "", fault, "FAIL"},
		{"the idle tap carried ua-a", false, "", "", "", "ua-a", offered, "INVALID"},
		{"the second call by the other relay", false, "", "", "", "ua-c", offered, "PASS"},
		{"no record of the second call", true, "", "", "", "", offered, "INVALID"},
	} {
		dir := formalDir(t, tc.idle, "{}", 0)
		file, variant := filepath.Join(dir, "run.json"), "port-block"
		if tc.stop {
			variant = "stop-relay"
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, file, strings.Replace(string(b), `"caseID": "M01",`, `"caseID": "M20", "variant": "`+variant+`",`, 1))
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			s := seen(kinds...)
			if tc.result == "" {
				s.Judgments = slices.DeleteFunc(s.Judgments, func(j judge.Judgment) bool { return j.Kind == tc.kind })
			}
			for i := range s.Judgments {
				if j := &s.Judgments[i]; j.Kind == tc.kind {
					j.Result, j.Reasons = tc.result, []string{tc.reason}
				}
			}
			return offline.Result{Seen: s}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		r, err := JudgeFormal(dir, oracle.Params{}, tc.path, files, nil)
		if err != nil || r.CaseID != "M20" || r.Verdict.Value != tc.want {
			t.Errorf("%s: %s verdict %+v, %v; want M20 %s", tc.name, r.CaseID, r.Verdict, err, tc.want)
		}
		if got := slices.ContainsFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-second-call" }); got != tc.stop {
			t.Errorf("%s: judged the second call: %v, want %v", tc.name, got, tc.stop)
		}
	}
}

// secondCallFiles lays out in dir, the run r of M10, the evidence of the call
// that relay-1 refused and relay-2 took beside r's own.
func secondCallFiles(t *testing.T, dir string, r runjson.Run) {
	t.Helper()
	gt := g2Topology()
	relay1, relay2 := gt.Relays[1], gt.Relays[0]
	udps := slices.Concat(offered(t, gt, "ua-a", "a1", relay1), offered(t, gt, "ua-c", "c1", relay1)[:2],
		offered(t, gt, "ua-c", "c1", relay2)[1:], []capture.UDP{response(t, gt, "ua-c", "c1", "200 OK", "d")})
	for i := range udps {
		udps[i].At = r.Start.Add(time.Duration(i) * time.Millisecond)
	}
	top, err := json.Marshal(gt)
	if err != nil {
		t.Fatal(err)
	}
	tries, err := json.Marshal(secondCall{Tries: []pick{{CallID: "c1"}}, ToTag: "d"})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{topologyFile: string(top), secondCallFile: string(tries), "capture/bridge.pcap": ""} {
		writeFile(t, filepath.Join(dir, name), body)
	}
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
}

// A formal run of M10 passes when both of its calls are judged. It is
// INVALID when run.json lacks the second, unless the first fails.
func TestJudgeFormalM10(t *testing.T) {
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	offered := runjson.Judgment{ID: "path-offered", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	for _, tc := range []struct {
		name   string
		second bool          // run.json has the second call's directions
		length time.Duration // of the second call
		fail   string        // the sender of the direction that fails
		want   runjson.VerdictValue
		reason string
	}{
		{"both calls", true, 20 * time.Second, "", "PASS", ""},
		{"the second call fails", true, 20 * time.Second, "ua-d", "FAIL", "content/tone: silence"},
		{"the second call is cut", true, 6 * time.Second, "", "INVALID", "execution/call-length: the call from ua-c to ua-d lasted 6s of 20s"},
		{"no second call", false, 20 * time.Second, "", "INVALID", "observation-requirement/call-directions: run.json has no direction from ua-c to ua-d"},
		{"no second call, the first fails", false, 20 * time.Second, "ua-a", "FAIL", "content/tone: silence"},
	} {
		dir := formalDir(t, "", "{}", 0)
		callTap(t, dir, 20*time.Second, tc.length)
		file := filepath.Join(dir, "run.json")
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		r, err := runjson.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		secondCallFiles(t, dir, r)
		r.CaseID, r.Variant = "M10", "planned"
		r.Resolved.CallIDs, r.Events.Calls = append(r.Resolved.CallIDs, "c1"), 2
		s, peer := seen(m01Kinds...), map[string]string{"ua-c": "ua-d", "ua-d": "ua-c"}
		for i, ua := range []string{"ua-c", "ua-d"} {
			u := r.UAs[i]
			u.Name = runjson.Name(ua)
			r.UAs = append(r.UAs, u)
			if !tc.second {
				continue
			}
			d := r.Directions[0]
			d.CallID, d.From, d.To = "c1", runjson.Name(ua), runjson.Name(peer[ua])
			r.Directions = append(r.Directions, d)
			for _, k := range m01Kinds {
				j := seen(k).Judgments[0]
				j.ID, j.Direction = string(k)+"-"+ua, judge.Direction{CallID: "c1", From: ua, To: peer[ua]}
				s.Judgments = append(s.Judgments, j)
			}
		}
		for i := range s.Judgments {
			if j := &s.Judgments[i]; j.Kind == judge.Pass && j.Direction.From == tc.fail {
				j.Result, j.Reasons = judge.Fail, []string{"content/tone: silence"}
			}
		}
		var out bytes.Buffer
		if err := r.Encode(&out); err != nil {
			t.Fatal(err)
		}
		writeFile(t, file, out.String())
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			return offline.Result{Seen: s}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		r, err = JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{offered}, files, nil)
		if err != nil || r.Verdict.Value != tc.want || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
			t.Errorf("%s: verdict %+v, %v; want %s with %q", tc.name, r.Verdict, err, tc.want, tc.reason)
		}
		if !slices.ContainsFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-second-call" && j.Result == "holds" }) {
			t.Errorf("%s: the second call's relays do not hold: %+v", tc.name, r.Judgments)
		}
	}
}

// answeredBy makes the call of the run formalDir laid out in dir one that
// ua answered in ua-b's place.
func answeredBy(t *testing.T, dir, ua string) {
	t.Helper()
	ip := netip.AddrFrom4([4]byte(topologyIP(t, ua)))
	for _, name := range []string{"run.json", netemCalibrationFile} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name), strings.NewReplacer("ua-b", ua, "10.77.0.22", ip.String()).Replace(string(b)))
	}
	read := readCapture
	readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
		udps, st, err := read(p)
		for i := range udps {
			if udps[i].Dst.Addr() == netip.MustParseAddr("10.77.0.22") {
				udps[i].Dst = netip.AddrPortFrom(ip, udps[i].Dst.Port())
			}
		}
		return udps, st, err
	}
}

// A formal run of X01 passes when both the call and the branch that only
// rang are judged, fails when that branch got media, and is INVALID
// without its judgment.
func TestJudgeFormalX01(t *testing.T) {
	offered := runjson.Judgment{ID: "path-offered", Kind: "path", Result: "holds", Evidence: []runjson.ID{"g2-relayepoch"}}
	files := []runjson.File{{ID: "g2-relayepoch", Kind: "api-snapshot", Path: "g2/relayepoch.json",
		SHA256: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", Bytes: 2}}
	kinds := []judge.Kind{judge.SDP, judge.Packets, judge.RTCP, judge.RecordingLength, judge.WAVAnchors, judge.Pass, judge.OwnFrequency, judge.Crosstalk}
	for _, tc := range []struct {
		variant string
		src     string       // the UA on the idle tap
		fork    judge.Result // none if empty
		want    runjson.VerdictValue
		reason  string
	}{
		{"first", "ua-d", judge.Holds, "PASS", ""},
		{"first", "ua-d", judge.Fail, "FAIL", "content/fork: the branch got media"},
		{"first", "ua-d", "", "INVALID", "fork"},
		{"second", "ua-b", judge.Holds, "PASS", ""},
		{"second", "ua-d", judge.Holds, "FAIL", "content/path-idle: tap-lm-ua-1 saw 1 datagrams"},
	} {
		dir := formalDir(t, tc.src, "{}", 0)
		if tc.variant == "second" {
			answeredBy(t, dir, "ua-d")
			relist(t, dir)
		}
		file := filepath.Join(dir, "run.json")
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, file, strings.Replace(string(b), `"caseID": "M01",`, `"caseID": "X01", "variant": "`+tc.variant+`",`, 1))
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			s := seen(kinds...)
			if tc.fork != "" {
				j := seen(judge.Fork).Judgments[0]
				if j.Result = tc.fork; tc.fork == judge.Fail {
					j.Reasons = []string{"content/fork: the branch got media"}
				}
				s.Judgments = append(s.Judgments, j)
			}
			if tc.variant == "second" {
				for i := range s.Judgments {
					d := &s.Judgments[i].Direction
					d.From, d.To = strings.Replace(d.From, "ua-b", "ua-d", 1), strings.Replace(d.To, "ua-b", "ua-d", 1)
				}
			}
			return offline.Result{Seen: s}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
		}
		r, err := JudgeFormal(dir, oracle.Params{}, []runjson.Judgment{offered}, files, nil)
		if err != nil {
			t.Fatalf("%s, fork %q: %v", tc.variant, tc.fork, err)
		}
		if v := r.Verdict; v.Value != tc.want || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
			t.Errorf("%s, fork %q: verdict %+v, want %s with %q", tc.variant, tc.fork, *v, tc.want, tc.reason)
		}
	}
}
