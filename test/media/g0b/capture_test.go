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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestCaptureIfaces(t *testing.T) {
	want := []string{"lab-media", "lm-cp", "lm-worker-a", "lm-worker-b", "lm-ua-1", "lm-ua-2"}
	if got := CaptureIfaces(lab.G0b()); !slices.Equal(got, want) {
		t.Errorf("CaptureIfaces = %q, want %q", got, want)
	}
}

func TestHostTcpdumpCommand(t *testing.T) {
	fakeSudo(t, "", 0) // a command that starts never reaches the real sudo
	td := HostTcpdump(t.TempDir())
	if td.Ready != g0a.ReadyListening || td.Interrupt != nil {
		t.Errorf("HostTcpdump is not ReadyListening with no Interrupt: %+v", td)
	}
	c := td.Command("lm-ua-1")
	want := []string{"sudo", "-n", "--", "tcpdump", "-i", "lm-ua-1", "--immediate-mode", "-B", "16384", "-s", "0", "-U", "-w", "-"}
	if c.Err != nil || !slices.Equal(c.Args, want) {
		t.Errorf("command %q, %v; want %q", c.Args, c.Err, want)
	}
	for _, iface := range []string{"eth0", "lm-other", "lg-x; kill 1"} {
		c := td.Command(iface)
		if err := c.Start(); err == nil {
			_ = c.Process.Kill()
			_ = c.Wait()
			t.Errorf("%s: command %q starts", iface, c.Args)
		}
	}
}

// fakeSudo puts a sudo on PATH that runs a tcpdump stand-in: it writes
// before it listens, as tcpdump writes the pcap header, its first line is
// tcpdump's listening line, with no pid, and SIGINT makes it print its
// counts and exit with code. On interface fail it exits at once instead.
// It logs its argv to the returned file, its pid to pids and, on SIGINT,
// to pids.int.
func fakeSudo(t *testing.T, fail string, code int) (log, pids string) {
	dir := t.TempDir()
	log, pids = filepath.Join(dir, "argv"), filepath.Join(dir, "pids")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + log + `"
echo $$ >> "` + pids + `"
if [ "$5" = "` + fail + `" ]; then echo "tcpdump: $5: No such device exists" >&2; exit 1; fi
trap 'echo $$ >> "` + pids + `.int"; echo "3 packets captured" >&2; echo "0 packets dropped by kernel" >&2; exit ` + strconv.Itoa(code) + `' INT
printf abc
echo "tcpdump: listening on $5, link-type EN10MB (Ethernet), snapshot length 262144 bytes" >&2
while :; do printf abc; sleep 0.01; done
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if p := HostTcpdump(t.TempDir()).Command("lm-ua-1").Path; filepath.Dir(p) != dir {
		t.Fatalf("the capture command is %s, not the fake sudo in %s", p, dir)
	}
	return log, pids
}

func TestHostCaptureFirstLineIsListening(t *testing.T) {
	log, _ := fakeSudo(t, "", 0)
	dir := t.TempDir()
	pcap, stderr := filepath.Join(dir, "tap-lm-ua-1.pcap"), filepath.Join(dir, "tap-lm-ua-1.stderr")
	c, err := HostTcpdump(t.TempDir()).StartFiles(t.Context(), "lm-ua-1", pcap, stderr)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err != nil || res.ExitCode != 0 || !res.DropsKnown {
		t.Errorf("Stop = %+v, %v", res, err)
	}
	if b, err := os.ReadFile(pcap); err != nil || len(b) == 0 {
		t.Errorf("%s: %d bytes, %v", pcap, len(b), err)
	}
	b, err := os.ReadFile(log)
	if err != nil || strings.TrimSpace(string(b)) != "-n -- tcpdump -i lm-ua-1 --immediate-mode -B 16384 -s 0 -U -w -" {
		t.Errorf("sudo ran %q, %v", b, err)
	}
	if strings.Contains(string(b), "kill") {
		t.Errorf("a kill went through sudo: %q", b)
	}
}

// bridgeStats answers ip -s -j link show lab-media with tx_dropped 12,
// then 15.
func bridgeStats(t *testing.T) func(context.Context, ...string) ([]byte, error) {
	n := 12
	return func(_ context.Context, argv ...string) ([]byte, error) {
		if got := strings.Join(argv, " "); got != "ip -s -j link show lab-media" {
			return nil, fmt.Errorf("host ran %q", got)
		}
		out := fmt.Sprintf(`[{"ifname":"lab-media","stats64":{"tx":{"dropped":%d}}}]`, n)
		n += 3
		return []byte(out), nil
	}
}

func TestCaptureLinkStatsReadFails(t *testing.T) {
	fakeSudo(t, "", 0)
	dir := captureDir(t)
	fail := func(context.Context, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }
	cs, err := StartCaptures(t.Context(), HostTcpdump(t.TempDir()), fail, lab.G0b(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, f := range g0a.LinkStatsFiles {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if want := `{"error":"ip -s -j link show lab-media: exit status 1"}`; string(b) != want {
			t.Errorf("%s = %q, %v; want %s", f, b, err, want)
		}
	}
}

// captureDir is a run directory with the capture directory Prepare makes.
func captureDir(t *testing.T) string {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHostTcpdumpExitCode(t *testing.T) {
	fakeSudo(t, "", 3)
	dir := captureDir(t)
	cs, err := StartCaptures(t.Context(), HostTcpdump(t.TempDir()), bridgeStats(t), lab.G0b(), dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.Stop(t.Context())
	if err == nil || len(res) != 6 {
		t.Errorf("Stop = %+v, %v; want six results and the exit codes as an error", res, err)
	}
	for _, f := range []string{"tcpdump.exit", "tap-lm-cp.exit", "tap-lm-ua-2.exit"} {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f)); string(b) != "3\n" {
			t.Errorf("%s = %q, %v; want 3 and a newline", f, b, err)
		}
	}
	for _, f := range []string{"bridge.pcap", "tcpdump.stderr", "tap-lm-worker-a.pcap", "tap-lm-worker-a.stderr"} {
		if fi, err := os.Stat(filepath.Join(dir, "capture", f)); err != nil || fi.Size() == 0 {
			t.Errorf("%s: %v", f, err)
		}
	}
	// Each capture's times and command line, for run.json.
	for _, iface := range CaptureIfaces(lab.G0b()) {
		var cr g0a.CaptureRecord
		_, _, _, record := captureFiles(dir, iface)
		b, err := os.ReadFile(record)
		if err == nil {
			err = json.Unmarshal(b, &cr)
		}
		if err != nil || cr.Start.IsZero() || cr.SignalAt.Before(cr.Start) || cr.End.Before(cr.SignalAt) || cr.Stop.ExitCode != 3 ||
			!slices.Contains(cr.Argv, "--immediate-mode") || !slices.Contains(cr.Argv, iface) {
			t.Errorf("%s: %+v, %v", record, cr, err)
		}
	}
}

func TestCaptureSixthFails(t *testing.T) {
	_, pids := fakeSudo(t, "lm-ua-2", 0)
	dir := captureDir(t)
	if _, err := StartCaptures(t.Context(), HostTcpdump(t.TempDir()), bridgeStats(t), lab.G0b(), dir); err == nil || !strings.Contains(err.Error(), "lm-ua-2") {
		t.Fatalf("StartCaptures = %v, want the failure on lm-ua-2", err)
	}
	for _, f := range []string{"tcpdump.exit", "tap-lm-cp.exit", "tap-lm-worker-a.exit", "tap-lm-worker-b.exit", "tap-lm-ua-1.exit"} {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f)); string(b) != "0\n" {
			t.Errorf("%s = %q, %v", f, b, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "capture", "tap-lm-ua-2.stderr")); !strings.Contains(string(b), "No such device") {
		t.Errorf("the failed capture's stderr = %q, %v", b, err)
	}
	// Stopped by SIGINT, which sudo passes on, not by a kill it would not.
	if b, err := os.ReadFile(pids + ".int"); err != nil || len(strings.Fields(string(b))) != 5 {
		t.Errorf("captures that got SIGINT: %q, %v; want the five started", b, err)
	}
	b, err := os.ReadFile(pids)
	if err != nil || len(strings.Fields(string(b))) != 6 {
		t.Fatalf("pids %q, %v", b, err)
	}
	for _, p := range strings.Fields(string(b)) {
		pid, _ := strconv.Atoi(p)
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("capture process %d left: %v", pid, err)
		}
	}
}

// relayStandIn runs relayTcpdump without sudo, with script as tcpdump.
func relayStandIn(t *testing.T, script string) g0a.Tcpdump {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tcpdump"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return g0a.Tcpdump{Ready: g0a.ReadyStdin, Command: func(string) *exec.Cmd {
		argv := relayTcpdump("lo", "tcp port 1")
		return exec.Command(argv[3], argv[4:]...)
	}}
}

// The wrapper on a relay's VM turns the end of its stdin into SIGINT to
// tcpdump, which then prints its counts and exits 0.
func TestRelayTcpdump(t *testing.T) {
	dir := t.TempDir()
	log, gotINT := filepath.Join(dir, "argv"), filepath.Join(dir, "int")
	td := relayStandIn(t, `echo "$$ $*" > "`+log+`"
trap ': > "`+gotINT+`"; echo "1 packet captured" >&2; echo "0 packets dropped by kernel" >&2; exit 0' INT
printf abc
echo "tcpdump: listening on $2, link-type EN10MB (Ethernet), snapshot length 262144 bytes" >&2
while :; do sleep 0.01; done
`)
	c, err := td.StartFiles(t.Context(), "lo", filepath.Join(dir, "pcap"), filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
		t.Fatal("tcpdump ended before its stdin did")
	case <-time.After(200 * time.Millisecond):
	}
	res, err := c.Stop()
	if err != nil || res.ExitCode != 0 || !res.DropsKnown || !res.Signaled {
		t.Errorf("Stop = %+v, %v", res, err)
	}
	b, err := os.ReadFile(log)
	pid, args, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	if err != nil || args != "-i lo --immediate-mode -B 16384 -s 0 -U -w - tcp port 1" {
		t.Errorf("tcpdump ran with %q, %v", args, err)
	}
	if _, err := os.Stat(gotINT); err != nil {
		t.Errorf("tcpdump got no SIGINT: %v", err)
	}
	n, _ := strconv.Atoi(pid)
	if err := syscall.Kill(n, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("tcpdump %d left: %v", n, err)
	}
}

// A tcpdump that fails ends the session at once: the background reader
// does not hold its output.
func TestRelayTcpdumpFails(t *testing.T) {
	td := relayStandIn(t, `echo "tcpdump: $2: No such device exists" >&2; exit 1`)
	dir := t.TempDir()
	start := time.Now()
	if _, err := td.StartFiles(t.Context(), "lo", filepath.Join(dir, "pcap"), filepath.Join(dir, "stderr")); err == nil || !strings.Contains(err.Error(), "No such device") {
		t.Errorf("StartFiles = %v, want tcpdump's error", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("StartFiles took %v", d)
	}
}

// On the G2 path the run captures lo on each relay's VM over ssh, after
// the host's captures and once its tcpdump's versions are read. Off the
// G2 path it does not.
func TestBackendCaptureG2(t *testing.T) {
	fakeSudo(t, "", 0)
	bin := t.TempDir()
	pcap := filepath.Join(bin, "pcap")
	if err := os.WriteFile(pcap, emptyPCAP, 0o600); err != nil {
		t.Fatal(err)
	}
	// Each argument a line, one file per call.
	ssh := `#!/bin/sh
printf '%s\n' "$@" > "` + bin + `/argv.$$"
cat "` + pcap + `"
echo "tcpdump: listening on lo, link-type EN10MB (Ethernet), snapshot length 262144 bytes" >&2
cat >/dev/null
echo "0 packets captured" >&2; echo "0 packets dropped by kernel" >&2
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	failOn, broken := "", ""
	vms := &fakeVMs{t: t, answer: func(c vmCall) (string, string, error) {
		switch {
		case c.host == failOn:
			return "", "", errors.New("exit status 255")
		case c.argv[1] == "-r":
			return string(fakeFilter(t, c.stdin, c.argv[len(c.argv)-1], broken)), "", nil
		}
		return "tcpdump version 4.99.5\nlibpcap version 1.10.5 (with TPACKET_V3)\n", "", nil
	}}
	stats := bridgeStats(t)
	run := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "ssh" {
			return vms.exec(ctx, argv, stdin)
		}
		out, err := stats(ctx, argv...)
		return out, nil, err
	}
	d := Deps{Exec: run, SSH: testSSH(t), Lab: lab.G0b(), Topology: g2Topology(), StateDir: t.TempDir()}
	dir := captureDir(t)
	for _, g2 := range []bool{false, true} {
		d.G2 = g2
		cs, err := labOps{d}.startCaptures(t.Context(), RunContext{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cs.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if calls, _ := filepath.Glob(filepath.Join(bin, "argv.*")); !g2 && len(calls) > 0 {
			t.Fatalf("off the G2 path: %d captures over ssh", len(calls))
		}
	}
	wa, wb := mgmtOf(t, "worker-a"), mgmtOf(t, "worker-b")
	// relay-2 first, as g2Topology lists it; each filter is checked first.
	if got, want := vms.argvs(), []string{wb + ": tcpdump --version", wb + ": tcpdump -r - -w - tcp port 26439",
		wa + ": tcpdump --version", wa + ": tcpdump -r - -w - tcp port 26450"}; !slices.Equal(got, want) {
		t.Errorf("ssh commands %q, want %q", got, want)
	}
	calls, _ := filepath.Glob(filepath.Join(bin, "argv.*"))
	var hosts []string
	for _, f := range calls {
		b, err := os.ReadFile(f)
		args := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		if err != nil || len(args) < 3 || args[len(args)-2] != "--" || unquote(t, args[len(args)-1])[3] != "sh" {
			t.Fatalf("ssh %q, %v; want the capture of lo", args, err)
		}
		hosts = append(hosts, args[len(args)-3])
	}
	slices.Sort(hosts)
	if want := []string{"dravoip@" + wa, "dravoip@" + wb}; !slices.Equal(hosts, want) {
		t.Errorf("captures on %q, want %q", hosts, want)
	}
	// Each record keeps the VM's versions, its filter, the command run
	// there and when the pcap's last bytes came; the filter's check is
	// beside it.
	for vm, filter := range map[string]string{"worker-a": "tcp port 26450", "worker-b": "tcp port 26439"} {
		var cr g0a.CaptureRecord
		_, _, _, record := relayFiles(dir, vm)
		b, err := os.ReadFile(record)
		if err == nil {
			err = json.Unmarshal(b, &cr)
		}
		if err != nil || cr.Tcpdump != "4.99.5" || cr.Libpcap != "1.10.5" || cr.Filter != filter || cr.Interface != "lo" || !slices.Equal(cr.Argv, relayTcpdump("lo", filter)) ||
			cr.Start.IsZero() || cr.SignalAt.Before(cr.Start) || cr.Stop.ExitCode != 0 || cr.LastWriteAt.IsZero() || cr.LastWriteAt.After(cr.End) {
			t.Errorf("%s: %+v, %v", record, cr, err)
		}
		b, err = os.ReadFile(relayFilterFile(dir, vm))
		if err != nil || strings.Count(string(b), "keep true, kept true") != 2 || strings.Count(string(b), "keep false, kept false") != 2 {
			t.Errorf("%s's filter check %q, %v", vm, b, err)
		}
	}
	// X04 and M12 capture worker-a's every interface, with its media and
	// gate, once that filter's check passes.
	filter := relayFilter(d.Topology.Relays[1:], true)
	for _, id := range []string{"X04", "M12"} {
		dir = captureDir(t)
		rc := RunContext{Dir: dir, Item: &Item{Item: baseline.Item{CaseID: id}}}
		if cs, err := (labOps{d}).startCaptures(t.Context(), rc); err != nil {
			t.Fatal(err)
		} else if _, err := cs.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		var cr g0a.CaptureRecord
		_, _, _, record := relayFiles(dir, "worker-a")
		b, err := os.ReadFile(record)
		if err == nil {
			err = json.Unmarshal(b, &cr)
		}
		if err != nil || cr.Interface != "any" || cr.Filter != filter || !slices.Equal(cr.Argv, relayTcpdump("any", filter)) {
			t.Errorf("%s: worker-a's record %+v, %v; want any and %q", id, cr, err, filter)
		}
	}
	if check := wa + ": tcpdump -r - -w - " + filter; !slices.Contains(vms.argvs(), check) {
		t.Errorf("ssh commands %q; want %q", vms.argvs(), check)
	}
	// N01 also captures ua-1's end of ua-a's veth, whole.
	dir = captureDir(t)
	if cs, err := (labOps{d}).startCaptures(t.Context(), RunContext{Dir: dir, Item: n01}); err != nil {
		t.Fatal(err)
	} else if _, err := cs.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	var in g0a.CaptureRecord
	if err := readJSON(filepath.Join(dir, "capture", "nat-inside.json"), &in); err != nil || in.Tcpdump != "4.99.5" || in.Interface != "uanat0" ||
		in.Filter != "" || !slices.Equal(in.Argv, relayTcpdump("uanat0")) || in.LastWriteAt.IsZero() {
		t.Errorf("the record inside the NAT %+v, %v; want uanat0 without a filter", in, err)
	}
	if v := mgmtOf(t, "ua-1") + ": tcpdump --version"; !slices.Contains(vms.argvs(), v) {
		t.Errorf("ssh commands %q; want %q", vms.argvs(), v)
	}
	// A driver captures one relay's VM alone, with no bridge to read, by
	// the relays it is given.
	rs := slices.Clone(d.Topology.Relays[1:])
	rs[0].NGPort, rs[0].MediaMin, rs[0].MediaMax = 25002, 30000, 30099
	dir = captureDir(t)
	cs, err := StartRelayCaptures(t.Context(), d, dir, rs, true)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := cs.Stop(t.Context()); err != nil || len(res) != 1 {
		t.Errorf("Stop = %v, %v; want worker-a's capture", res, err)
	}
	var cr g0a.CaptureRecord
	_, _, _, record := relayFiles(dir, "worker-a")
	b, err := os.ReadFile(record)
	if err == nil {
		err = json.Unmarshal(b, &cr)
	}
	if want := relayFilter(rs, true); err != nil || cr.Interface != "any" || cr.Filter != want {
		t.Errorf("%s: %+v, %v; want the capture of any with %q", record, cr, err, want)
	}
	// A filter that keeps what it should not stops the run.
	broken = "all"
	if cs, err := (labOps{d}).startCaptures(t.Context(), RunContext{Dir: captureDir(t)}); cs != nil || err == nil || !strings.Contains(err.Error(), "is wrong on udp 40000 to 26439, tcp 40000 to 10248") {
		t.Fatalf("startCaptures = %v, %v; want the filter refused", cs, err)
	}
	broken = ""
	// When worker-a's capture cannot start, the run stops the others.
	failOn, dir = wa, captureDir(t)
	if cs, err := (labOps{d}).startCaptures(t.Context(), RunContext{Dir: dir}); cs != nil || err == nil || !strings.Contains(err.Error(), "worker-a") {
		t.Fatalf("startCaptures = %v, %v; want worker-a's failure", cs, err)
	}
	for _, f := range []string{"tcpdump.exit", "relay-worker-b.exit"} {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f)); string(b) != "0\n" {
			t.Errorf("%s = %q, %v; want the capture stopped", f, b, err)
		}
	}
	if cs, err := StartRelayCaptures(t.Context(), d, captureDir(t), rs, true); cs != nil || err == nil || !strings.Contains(err.Error(), "worker-a") {
		t.Errorf("StartRelayCaptures = %v, %v; want worker-a's failure", cs, err)
	}
}

func TestRelayVMs(t *testing.T) {
	top := g2Topology()
	top.Relays = append(top.Relays, top.Relays[1])
	if got, err := relayVMs(lab.G0b(), top); err != nil || !slices.Equal(got, []string{"worker-b", "worker-a"}) {
		t.Errorf("relayVMs = %q, %v; want each VM once", got, err)
	}
}

// mgmtOf is VM vm's management address.
func mgmtOf(t *testing.T, vm string) string {
	v, err := lab.G0b().VM(vm)
	if err != nil {
		t.Fatal(err)
	}
	return v.Mgmt.String()
}

func TestCaptureTail(t *testing.T) {
	if g0, g2 := captureTail(false), captureTail(true); g0 != time.Second || g2 != 3*time.Second {
		t.Errorf("captureTail = %v without G2, %v with; want 1s and 3s", g0, g2)
	}
}
