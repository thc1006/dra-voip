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
	"errors"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

const tcpdumpStderr = "pid 42\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n" +
	"3 packets captured\n3 packets received by filter\n0 packets dropped by kernel\n"

// goodRunDir lays out the files of a good M01 call that Analyze reads. The
// capture holds sipSteps, rtpFlow and ngFlow, except the delete reply,
// which reply writes.
func goodRunDir(t *testing.T, reply func(p *pcapFile)) string {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"capture", "logs", "ua-a/out", "ua-b/out"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := newPcapFileAt(t, filepath.Join(dir, "capture/bridge.pcap"))
	for _, s := range sipSteps() {
		p.udp(s.src, s.dst, s.msg)
	}
	for _, u := range rtpFlow() {
		p.udp(u.Src, u.Dst, u.Payload)
	}
	ngs := ngFlow()
	for _, u := range ngs[:len(ngs)-1] {
		p.udp(u.Src, u.Dst, u.Payload)
	}
	reply(p)
	writeFile(t, dir, "capture/tcpdump.stderr", tcpdumpStderr)
	writeFile(t, dir, "capture/tcpdump.exit", "0\n")
	writeFile(t, dir, "logs/dravoip-g0a-kamailio.log", kamLog)
	writeFile(t, dir, "capture/snmp-before.txt", snmpIdle)
	writeFile(t, dir, "capture/snmp-after.txt", snmpIdle)
	writeFile(t, dir, LinkStatsFiles[0], linkStats("12"))
	writeFile(t, dir, LinkStatsFiles[1], linkStats("12"))
	// Each UA recorded three seconds of the other's tone.
	for ua, f := range map[string]float64{"ua-a": tone.Frequencies[1], "ua-b": tone.Frequencies[0]} {
		out := filepath.Join(dir, ua, "out")
		writeUAOut(t, out, map[string]string{"wavpoll.txt": "100 200 -1\n5100 5200 44\n"})
		if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, tone.Sine(f, ToneAmplitude, 0, 8000, 3*8000)); err != nil {
			t.Fatal(err)
		}
		writePoll(t, out)
	}
	return dir
}

func writeFile(t *testing.T, dir, name, s string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func plainReply(p *pcapFile) {
	ngs := ngFlow()
	u := ngs[len(ngs)-1]
	p.udp(u.Src, u.Dst, u.Payload)
}

func analyze(dir string) []Check { return Analyze(dir, topology.G0a(), m01) }

// analyzeChecks is the number of checks Analyze makes.
const analyzeChecks = 46

// wantOnly fails unless exactly the named checks failed.
func wantOnly(t *testing.T, f map[string]error, names ...string) {
	t.Helper()
	if got := slices.Sorted(maps.Keys(f)); !slices.Equal(got, slices.Sorted(slices.Values(names))) {
		t.Errorf("failed %v, want only %q", f, names)
	}
}

func TestAnalyzeGood(t *testing.T) {
	checks := analyze(goodRunDir(t, plainReply))
	if f := failed(checks); len(checks) != analyzeChecks || len(f) > 0 {
		t.Errorf("%d checks, want %d; failed: %v", len(checks), analyzeChecks, f)
	}
}

func TestAnalyzeMissing(t *testing.T) {
	checks := analyze(t.TempDir())
	names := map[string]bool{}
	for _, c := range checks {
		if c.Err == nil {
			t.Errorf("%s passed on an empty directory", c.Name)
		}
		if c.Name == "" || names[c.Name] {
			t.Errorf("check name %q is empty or repeated", c.Name)
		}
		names[c.Name] = true
	}
	if len(checks) != analyzeChecks {
		t.Errorf("%d checks, want %d", len(checks), analyzeChecks)
	}
}

func TestAnalyzeCapture(t *testing.T) {
	dir := goodRunDir(t, func(p *pcapFile) {
		plainReply(p)
		// A record header for 100 bytes, then only 10 of them.
		hdr := []byte{0, 0, 0, 0, 0, 0, 0, 0, 100, 0, 0, 0, 100, 0, 0, 0}
		if _, err := p.f.Write(append(hdr, make([]byte, 10)...)); err != nil {
			t.Fatal(err)
		}
	})
	writeFile(t, dir, "capture/tcpdump.exit", "1\n")
	wantOnly(t, failed(analyze(dir)), "capture stopped", "capture read")

	dir = goodRunDir(t, plainReply)
	writeFile(t, dir, "capture/tcpdump.stderr", "pid 42\n")
	wantOnly(t, failed(analyze(dir)), "capture listening", "capture drops")

	// A frame cut by the snaplen inside its UDP payload.
	dir = goodRunDir(t, func(p *pcapFile) {
		plainReply(p)
		ip := fragments(t, ngKam, ngRelay1, make([]byte, 100), 1500)[0]
		eth := append([]byte{2, 0, 0, 0, 0, 2, 2, 0, 0, 0, 0, 1, 0x08, 0x00}, ip...)
		ci := gopacket.CaptureInfo{Timestamp: p.at, CaptureLength: 60, Length: len(eth)}
		if err := p.w.WritePacket(ci, eth[:60]); err != nil {
			t.Fatal(err)
		}
	})
	wantOnly(t, failed(analyze(dir)), "capture read")
}

func TestAnalyzeKamailioLog(t *testing.T) {
	dir := goodRunDir(t, plainReply)
	writeFile(t, dir, "logs/dravoip-g0a-kamailio.log", "")
	wantOnly(t, failed(analyze(dir)), "kamailio log")
	if err := os.Remove(filepath.Join(dir, "logs/dravoip-g0a-kamailio.log")); err != nil {
		t.Fatal(err)
	}
	wantOnly(t, failed(analyze(dir)), "kamailio log")
}

// A log of g2.cfg that kubelet did not read whole is void, but a line in it
// that fails the check still does.
func TestAnalyzeKamailioLogG2(t *testing.T) {
	const log = " 6(13) NOTICE: <script>: G2-READY\n"
	const warning = " 7(14) WARNING: <script>: G2-EVIDENCE-SOURCE item=cb ci=c1\n"
	const unread = `failed to read log file "/var/log/pods/x/0.log": input/output error`
	top := topology.G0a()
	top.G2 = true
	for _, tc := range []struct{ log, err, detail string }{
		{log, "", ""},
		{log + unread, "not judged", "void: kubelet did not read all of the log"},
		{log + " 7(14) WARN", "not judged", "void: the log ends in"},
		{log + warning + unread, "G2-EVIDENCE-SOURCE item=cb", ""},
		{unread, "not judged", "void: kubelet did not read all of the log"},
		{" 0(1) INFO: start\n", "no G2-READY", ""},
	} {
		dir := goodRunDir(t, plainReply)
		writeFile(t, dir, "logs/"+containerName(top, "kamailio")+".log", tc.log)
		checks := Analyze(dir, top, m01)
		c := checks[slices.IndexFunc(checks, func(c Check) bool { return c.Name == "kamailio log" })]
		if (c.Err == nil) != (tc.err == "") || c.Err != nil && !strings.Contains(c.Err.Error(), tc.err) || !strings.HasPrefix(c.Detail, tc.detail) {
			t.Errorf("log %q: %+v, want %q, %q", tc.log, c, tc.err, tc.detail)
		}
	}
}

func TestAnalyzeDeleteError(t *testing.T) {
	for _, body := range []string{
		// ok only inside another value.
		"d12:error-reason28:unrelated text: 6:result2:ok6:result5:errore",
		"d12:error-reason4:nope6:result5:errore",
	} {
		checks := analyze(goodRunDir(t, func(p *pcapFile) {
			u := ng(ngRelay1, ngKam, "d1", body)
			p.udp(u.Src, u.Dst, u.Payload)
		}))
		wantOnly(t, failed(checks), "ng delete")
		var b strings.Builder
		if err := WriteReport(&b, checks); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), "\nfailed ng delete: ") {
			t.Errorf("%s: report:\n%s", body, b.String())
		}
	}
}

func TestAnalyzeFragments(t *testing.T) {
	dir := goodRunDir(t, func(p *pcapFile) {
		for i, f := range fragments(t, ngRelay1, ngKam, []byte(deleteReply("d1", 7385)), 1500) {
			if i != 2 {
				p.ipFrame(f)
			}
		}
	})
	checks := analyze(dir)
	wantOnly(t, failed(checks), "capture fragments", "ng delete")
	i := slices.IndexFunc(checks, func(c Check) bool { return c.Name == "capture fragments" })
	if d := checks[i].Detail; !strings.Contains(d, "0 reassembled") || !strings.Contains(d, "4 dropped") {
		t.Errorf("capture fragments detail %q, want the reassembled and dropped counts", d)
	}
}

// snmpIdle and snmpReassembled are the Ip rows of /proc/net/snmp of the
// rootless network namespace in the NAT test of 2026-12-06, cut down, before
// the sends and after the wait that followed them, and a Udp row.
const (
	snmpIdle = "Ip: Forwarding DefaultTTL InReceives ReasmTimeout ReasmReqds ReasmOKs ReasmFails FragOKs FragFails FragCreates OutTransmits\n" +
		"Ip: 1 64 144426 0 0 0 0 0 0 0 144432\n" +
		"Udp: InDatagrams NoPorts\nUdp: 5 0\n"
	snmpReassembled = "Ip: Forwarding DefaultTTL InReceives ReasmTimeout ReasmReqds ReasmOKs ReasmFails FragOKs FragFails FragCreates OutTransmits\n" +
		"Ip: 1 64 145014 1 11 3 1 3 0 9 145020\n" +
		"Udp: InDatagrams NoPorts\nUdp: 5 0\n"
)

func TestAnalyzeFragCounters(t *testing.T) {
	const (
		caveat  = "analyzer input only"
		unknown = caveat + ": whether the bridge's network namespace reassembled fragments is not known: "
	)
	busy := strings.Replace(snmpIdle, "144426", "150000", 1)
	type fragCase struct {
		name, before, after string // "-" for no file
		want                string // in the fragments detail; "" for no caveat
	}
	cases := []fragCase{
		{"other traffic only", snmpIdle, busy, ""},
		{"reassembled", snmpIdle, snmpReassembled, caveat + ": the IPv4 reassembly and fragmentation counters of the bridge's network namespace " +
			"changed during the capture (ReasmReqds 0 to 11, ReasmOKs 0 to 3, ReasmFails 0 to 1, FragOKs 0 to 3, FragCreates 0 to 9), " +
			"so the capture may show reassembled datagrams instead of the fragments sent, and the receiver may get them cut again"},
		// In one namespace they only go up, so a decrease counts too.
		{"decreased", snmpReassembled, snmpIdle, caveat + ": the IPv4 reassembly and fragmentation counters of the bridge's network namespace " +
			"changed during the capture (ReasmReqds 11 to 0, "},
		{"no after", snmpIdle, "-", unknown + "open "},
		{"no values", "Ip: Forwarding\n", snmpIdle, unknown + "capture/snmp-before.txt: want one Ip header and one Ip value line"},
	}
	for _, k := range []string{"ReasmReqds", "ReasmOKs", "ReasmFails", "FragOKs", "FragFails", "FragCreates"} {
		cases = append(cases, fragCase{"no " + k, strings.Replace(snmpIdle, " "+k+" ", " Other ", 1), snmpIdle,
			unknown + "capture/snmp-before.txt: no " + k})
	}
	for _, tc := range cases {
		dir := goodRunDir(t, plainReply)
		for name, s := range map[string]string{"capture/snmp-before.txt": tc.before, "capture/snmp-after.txt": tc.after} {
			if s == "-" {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
				continue
			}
			writeFile(t, dir, name, s)
		}
		checks := analyze(dir)
		// The smoke checks are the same either way.
		wantOnly(t, failed(checks))
		i := slices.IndexFunc(checks, func(c Check) bool { return c.Name == "capture fragments" })
		switch d := checks[i].Detail; {
		case tc.want == "" && strings.Contains(d, caveat):
			t.Errorf("%s: capture fragments detail %q, want no caveat", tc.name, d)
		case !strings.Contains(d, tc.want):
			t.Errorf("%s: capture fragments detail %q, want %q", tc.name, d, tc.want)
		}
	}
}

func TestWriteReport(t *testing.T) {
	var b strings.Builder
	err := WriteReport(&b, []Check{
		{Name: "capture drops", Detail: "0 packets dropped by kernel"},
		{Name: "ua-a tone", Err: errors.New("643 Hz too quiet")},
		{Name: "capture stopped", Err: errors.Join(errors.New("tcpdump exited with 1"), errors.New("second line"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "ok capture drops (0 packets dropped by kernel)\n" +
		"failed ua-a tone: 643 Hz too quiet\n" +
		"failed capture stopped: tcpdump exited with 1; second line\n"
	if b.String() != want {
		t.Errorf("report:\n%s\nwant:\n%s", b.String(), want)
	}
	if strings.Contains(b.String(), "PASS") {
		t.Error("the report says PASS")
	}
}

func TestAnalyzeToneByUA(t *testing.T) {
	dir := t.TempDir()
	// ua-c recorded ua-d's 1987 Hz; ua-d, ua-c's 1523 Hz.
	for ua, f := range map[string]float64{"ua-c": 1987, "ua-d": 1523} {
		out := filepath.Join(dir, ua, "out")
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, tone.Sine(f, ToneAmplitude, 0, 8000, 3*8000)); err != nil {
			t.Fatal(err)
		}
		writePoll(t, out)
	}
	call := Call{"ua-c", "ua-d", 20 * time.Second}
	checks := Analyze(dir, topology.G0a(), call)
	for _, name := range []string{"ua-c tone", "ua-d tone"} {
		switch i := slices.IndexFunc(checks, func(c Check) bool { return c.Name == name }); {
		case i < 0:
			t.Errorf("no %s check", name)
		case checks[i].Err != nil:
			t.Errorf("%s: %v", name, checks[i].Err)
		}
	}
	// A call that Call.check refuses fails both.
	g := topology.G0a()
	g.UAs[slices.IndexFunc(g.UAs, func(u topology.UA) bool { return u.Name == "ua-d" })].Tone = 4
	for _, c := range Analyze(dir, g, call) {
		if strings.HasSuffix(c.Name, " tone") && c.Err == nil {
			t.Errorf("%s passed with ua-d on tone 4", c.Name)
		}
	}
}

// TestAnalyzeBesideNames: the second call's checks get names of their own.
func TestAnalyzeBesideNames(t *testing.T) {
	g := topology.G0a()
	checks := AnalyzeBeside(t.TempDir(), g, m01, Call{"ua-c", "ua-d", m01.Duration})
	names := map[string]bool{}
	for _, c := range checks {
		if c.Err == nil {
			t.Errorf("%s passed on an empty directory", c.Name)
		}
		if c.Name == "" || names[c.Name] {
			t.Errorf("check name %q is empty or repeated", c.Name)
		}
		names[c.Name] = true
	}
	captured := len(captureChecks(t.TempDir(), capture.Stats{}, nil))
	if want := 2*analyzeChecks - captured + 4; len(checks) != want {
		t.Errorf("%d checks, want %d", len(checks), want)
	}
	for _, n := range []string{"ua-c tone", "ua-c's call sip offer from caller", "ua-c's call rtp ua-c to relay-2", "ua-c's call ng offer", "ua-d crosstalk"} {
		if !names[n] {
			t.Errorf("no check %q", n)
		}
	}
}

// TestAnalyzeBesideKamailioLog: a G0-FAIL of the first call fails only
// that call's kamailio log check.
func TestAnalyzeBesideKamailioLog(t *testing.T) {
	inviteC := sipMsg("INVITE sip:ua-d@10.77.10.24 SIP/2.0", "1 INVITE", "c2", "ua-c", sdp("10.77.10.23", 4000))
	dir := goodRunDir(t, func(p *pcapFile) {
		plainReply(p)
		p.udp(netip.AddrPortFrom(netip.MustParseAddr("10.77.10.23"), sipKam.Port()), sipKam, inviteC)
	})
	writeFile(t, dir, "logs/dravoip-g0a-kamailio.log", kamLog+" 7(14) ERROR: <script>: G0-FAIL delete ci=c1\n")
	got := map[string]error{}
	for _, c := range AnalyzeBeside(dir, topology.G0a(), m01, Call{"ua-c", "ua-d", m01.Duration}) {
		if strings.HasSuffix(c.Name, "kamailio log") {
			got[c.Name] = c.Err
		}
	}
	if len(got) != 2 || got["kamailio log"] == nil || got["ua-c's call kamailio log"] != nil {
		t.Errorf("kamailio log checks %v, want ua-a's call's failed and ua-c's call's passed", got)
	}
}

// TestAnalyzeBesideCrosstalk: a recording with a tone of the other call
// fails its crosstalk check alone.
func TestAnalyzeBesideCrosstalk(t *testing.T) {
	dir := t.TempDir()
	f := tone.Frequencies
	for ua, peer := range map[string]float64{"ua-a": f[1], "ua-b": f[0], "ua-c": f[3], "ua-d": f[2]} {
		s := tone.Sine(peer, ToneAmplitude, 0, 8000, 3*8000)
		if ua == "ua-a" {
			// ua-d's tone at a tenth of ua-b's.
			for i, v := range tone.Sine(f[3], ToneAmplitude/10, 0, 8000, len(s)) {
				s[i] += v
			}
		}
		if err := os.MkdirAll(filepath.Join(dir, ua, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := wav.Write(filepath.Join(dir, ua, "out/rec.wav"), 8000, s); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]error{}
	for _, c := range AnalyzeBeside(dir, topology.G0a(), m01, Call{"ua-c", "ua-d", m01.Duration}) {
		if strings.HasSuffix(c.Name, " crosstalk") {
			got[c.Name] = c.Err
		}
	}
	if len(got) != 4 || got["ua-a crosstalk"] == nil || got["ua-b crosstalk"] != nil || got["ua-c crosstalk"] != nil || got["ua-d crosstalk"] != nil {
		t.Errorf("crosstalk checks %v, want four with only ua-a's failed", got)
	}
}

func TestAnalyzePortBlockTone(t *testing.T) {
	// ua-b recorded ua-a's tone up to the block 8 s in, then silence.
	dir := goodRunDir(t, plainReply)
	s := append(tone.Sine(tone.Frequencies[0], ToneAmplitude, 0, 8000, 8*8000), make([]int16, 12*8000)...)
	if err := wav.Write(filepath.Join(dir, "ua-b/out/rec.wav"), 8000, s); err != nil {
		t.Fatal(err)
	}
	writePoll(t, filepath.Join(dir, "ua-b/out"))
	wantOnly(t, failed(analyze(dir)), "ua-b tone")
	checks := AnalyzePortBlock(dir, topology.G0a(), m01)
	if f := failed(checks); len(checks) != analyzeChecks || len(f) > 0 {
		t.Errorf("%d checks, want %d; failed: %v", len(checks), analyzeChecks, f)
	}
	// Silence before the block still fails.
	if err := wav.Write(filepath.Join(dir, "ua-b/out/rec.wav"), 8000, make([]int16, 20*8000)); err != nil {
		t.Fatal(err)
	}
	writePoll(t, filepath.Join(dir, "ua-b/out"))
	wantOnly(t, failed(AnalyzePortBlock(dir, topology.G0a(), m01)), "ua-b tone")
}
