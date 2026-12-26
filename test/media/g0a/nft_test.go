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
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// fakeNftclock answers as nftclock does and appends each command to the
// file in $1.
const fakeNftclock = `while read -r verb rest; do
	echo "$verb $rest" >> "$1"
	case $verb in
	prep) h=$((h + 1)); echo "echo prep $rest # handle $h"; echo ok ;;
	inject) id=${rest%% *}; at=${INJECT_NS:-1000000000}; echo "echo $id ${rest#* }"; echo "inject $id $at $((at + 500000))" ;;
	list) [ "$rest" = "list table inet dravoip" ] && printf '%s\n' "$LISTING"; echo end ;;
	*) echo "error $verb unknown command" ;;
	esac
done
echo bye >&2`

// nftRuntime runs script as the attached container and records its argv.
func nftRuntime(t *testing.T, script string) (*containers.Runtime, *[]string, string) {
	log := filepath.Join(t.TempDir(), "commands")
	var argv []string
	return &containers.Runtime{Name: "podman", Attach: func(ctx context.Context, args ...string) *exec.Cmd {
		argv = args
		return exec.CommandContext(ctx, "sh", "-c", script, "sh", log)
	}}, &argv, log
}

func testNFTSpec() containers.Spec {
	return nftSpec(topology.G0a(), map[string]string{runLabel: "r1"}, "/bin/nftclock")
}

func TestStartNFT(t *testing.T) {
	rt, argv, log := nftRuntime(t, fakeNftclock)
	n, err := StartNFT(t.Context(), rt, testNFTSpec(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := n.Close()
	if err != nil || stderr != "bye\n" {
		t.Errorf("Close = %q, %v; want the container's stderr", stderr, err)
	}
	want := "run -i --rm --pull=never --name dravoip-g0a-nft-helper --label io.dravoip.run=r1 --memory=16g --memory-swap=16g --log-driver k8s-file" +
		" --network container:dravoip-g0a-relay-1 --cap-add NET_ADMIN -v /bin/nftclock:/usr/local/bin/nftclock:ro " +
		NftHelperImage + " nftclock -a"
	if got := strings.Join(*argv, " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
	b, _ := os.ReadFile(log)
	if got := string(b); got != "prep add table inet dravoip\nprep add chain inet dravoip in { type filter hook input priority 0; }\n"+
		"prep add chain inet dravoip out { type filter hook output priority 0; }\n" {
		t.Errorf("nftclock got:\n%s", got)
	}
}

func TestStartNFTPrepError(t *testing.T) {
	rt, _, _ := nftRuntime(t, `read -r l; echo "detail prep Error: Could not process rule: Operation not permitted"
		echo "error prep Error: Could not process rule: Operation not permitted"; cat >/dev/null`)
	n, err := StartNFT(t.Context(), rt, testNFTSpec(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "Operation not permitted") {
		t.Errorf("StartNFT error = %v, want nft's", err)
	}
	if _, err := n.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestNFTNoReply(t *testing.T) {
	old := nftTimeout
	nftTimeout = 100 * time.Millisecond
	t.Cleanup(func() { nftTimeout = old })
	rt, _, _ := nftRuntime(t, "exec sleep 30")
	start := time.Now()
	n, err := StartNFT(t.Context(), rt, testNFTSpec(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no reply") {
		t.Errorf("StartNFT error = %v, want no reply", err)
	}
	if _, err := n.Close(); err == nil {
		t.Error("Close of a container that ignored its stdin: no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
}

// startNFT starts an NFT on the fake nftclock with run directory dir.
func startNFT(t *testing.T, script, dir string) *NFT {
	t.Helper()
	rt, _, _ := nftRuntime(t, script)
	n, err := StartNFT(t.Context(), rt, testNFTSpec(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = n.Close() })
	return n
}

func readings(t *testing.T, dir, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "injections", id+".readings.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const blockRule = `add rule inet dravoip in ip saddr 10.77.10.21 udp dport 20000-20255 counter drop comment "dravoip:block"`

func TestInjectObserved(t *testing.T) {
	dir := t.TempDir()
	in, err := startNFT(t, fakeNftclock, dir).Inject("block", "port-block", blockRule)
	if err != nil {
		t.Fatal(err)
	}
	eMin, eMax := time.Unix(1, 0).UTC(), time.Unix(1, 500000).UTC()
	if !in.Observed || in.EMin == nil || !in.EMin.Equal(eMin) || in.EMax == nil || !in.EMax.Equal(eMax) ||
		in.WidthMs == nil || *in.WidthMs != 0.5 || in.NotObservedReason != "" {
		t.Errorf("injection %+v, want [%v, %v] 0.5 ms wide", in, eMin, eMax)
	}
	if got, want := readings(t, dir, "block"), "echo block "+blockRule+"\ninject block 1000000000 1000500000\n"; got != want {
		t.Errorf("readings\n%s\nwant\n%s", got, want)
	}
}

func TestInjectNotObserved(t *testing.T) {
	dir := t.TempDir()
	n := startNFT(t, `while read -r verb id rest; do case $verb in
		prep) echo ok ;;
		*) echo "detail $id Error: Could not process rule: No such file or directory"
			echo "error $id Error: Could not process rule: No such file or directory" ;;
		esac; done`, dir)
	in, err := n.Inject("block", "port-block", blockRule)
	if err != nil {
		t.Fatal(err)
	}
	if in.Observed || in.EMax != nil || in.EMaxMain != nil || in.WidthMs != nil ||
		in.NotObservedReason != "Error: Could not process rule: No such file or directory" {
		t.Errorf("injection %+v, want not observed for nft's error", in)
	}
	if got := readings(t, dir, "block"); strings.Count(got, "\n") != 2 || !strings.HasPrefix(got, "detail block Error:") {
		t.Errorf("readings %q, want both lines", got)
	}
}

func TestInjectFields(t *testing.T) {
	r, dir := smokeRun(t)
	t.Setenv("INJECT_NS", strconv.FormatInt(r.Start.Add(10*time.Second).UnixNano(), 10))
	n := startNFT(t, fakeNftclock, dir)
	in, err := n.Inject("block", "port-block", blockRule)
	if err != nil {
		t.Fatal(err)
	}
	in.NFTCounter = &runjson.NFTCounter{After: 7}
	r.CaseID, r.Variant, r.Injections, r.Events.FaultInjections = "M20", "port-block", []runjson.Injection{in}, 1
	r.Build.Tools.Nftclock = runjson.SHA256(strings.Repeat("a", 64))
	if r.Files, err = evidenceFiles(dir, m01); err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

const holdMatch = "ip saddr 10.77.10.22 udp dport 20000-20255"

func TestHold(t *testing.T) {
	dir := t.TempDir()
	n := startNFT(t, fakeNftclock, dir)
	release, err := n.Hold("unblock", holdMatch)
	want := `replace rule inet dravoip in handle 4 ` + holdMatch + ` counter comment "dravoip:unblock"`
	if err != nil || release != want {
		t.Fatalf("Hold = %q, %v; want %q", release, err, want)
	}
	in, err := n.Inject("unblock", "unblock", release)
	if err != nil || !in.Observed || in.Rule != release {
		t.Errorf("Inject = %+v, %v; want the release observed", in, err)
	}
	want = "echo prep add rule inet dravoip in " + holdMatch + ` counter drop comment "dravoip:unblock" # handle 4` +
		"\nok\necho unblock " + release + "\ninject unblock 1000000000 1000500000\n"
	if got := readings(t, dir, "unblock"); got != want {
		t.Errorf("readings\n%s\nwant\n%s", got, want)
	}
}

func TestInjectHold(t *testing.T) {
	dir := t.TempDir()
	script := `while read -r verb id rest; do
	case $id in
	bad) echo "error bad Error: x" ;;
	back) echo "echo $id $rest # handle 8"; echo "inject $id 2000000000 1000000000" ;;
	quiet) echo "inject $id 1000000000 1000500000" ;;
	*) echo "echo $id $rest # handle 7"; echo "inject $id 1000000000 1000500000" ;;
	esac
done`
	n := startNFT(t, script, dir)
	in, release, err := n.InjectHold("media-b", "port-block", holdMatch)
	want := `replace rule inet dravoip in handle 7 ` + holdMatch + ` counter comment "dravoip:media-b"`
	if err != nil || release != want || !in.Observed || in.Rule != `add rule inet dravoip in `+holdMatch+` counter drop comment "dravoip:media-b"` {
		t.Errorf("InjectHold = %+v, %q, %v; want the drop observed and release %q", in, release, err, want)
	}
	if in, release, err := n.InjectHold("bad", "port-block", holdMatch); err != nil || release != "" || in.Observed {
		t.Errorf("InjectHold of a drop nft refused = %+v, %q, %v; want it not observed and no release", in, release, err)
	}
	// The clock stepped back while nft loaded the drop: not observed, but loaded.
	want = `replace rule inet dravoip in handle 8 ` + holdMatch + ` counter comment "dravoip:back"`
	if in, release, err := n.InjectHold("back", "port-block", holdMatch); err != nil || release != want || in.Observed {
		t.Errorf("InjectHold of a drop with a bad reply = %+v, %q, %v; want it not observed and release %q", in, release, err, want)
	}
	if in, release, err := n.InjectHold("quiet", "port-block", holdMatch); err == nil || !strings.Contains(err.Error(), "no handle") || release != "" || !in.Observed {
		t.Errorf("InjectHold of a drop without an echo = %+v, %q, %v; want it observed, no release and an error of no handle", in, release, err)
	}
}

func TestInjectHoldOutChain(t *testing.T) {
	rt, _, _ := nftRuntime(t, `while read -r verb id rest; do echo "echo $id $rest # handle 3"; echo "inject $id 1000000000 1000500000"; done`)
	table := NFTTable{Name: "bridge dravoip_lab", Chain: "pre", OutChain: "post", Host: "lab-host"}
	n, err := AttachNFT(t.Context(), func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error) {
		return rt.RunAttached(ctx, testNFTSpec(), stderr)
	}, table, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = n.Close() })
	for _, tc := range []struct{ match, chain string }{{`iifname "lg-worker-a"`, "pre"}, {`oifname "lg-worker-a"`, "post"}} {
		in, release, err := n.InjectHold("cut-"+tc.chain, "cut", tc.match)
		rule := "add rule bridge dravoip_lab " + tc.chain + " " + tc.match + ` counter drop comment "dravoip:cut-` + tc.chain + `"`
		want := "replace rule bridge dravoip_lab " + tc.chain + " handle 3 " + tc.match + ` counter comment "dravoip:cut-` + tc.chain + `"`
		if err != nil || in.Rule != rule || release != want {
			t.Errorf("InjectHold(%s) = %q, %q, %v; want %q and %q", tc.match, in.Rule, release, err, rule, want)
		}
	}
}

func TestHoldErrors(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"no handle", `while read -r l; do echo "echo prep x"; echo ok; done`, "no handle"},
		{"rejected", `while read -r l; do case $l in *unblock*) echo "error prep Error: x" ;; *) echo ok ;; esac; done`, "Error: x"},
	} {
		n := startNFT(t, tc.script, t.TempDir())
		if _, err := n.Hold("unblock", holdMatch); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Hold error = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestAttachNFT(t *testing.T) {
	log := filepath.Join(t.TempDir(), "commands")
	start := func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error) {
		c := exec.CommandContext(ctx, "sh", "-c", fakeNftclock, "sh", log)
		c.Stderr = stderr
		in, _ := c.StdinPipe()
		out, _ := c.StdoutPipe()
		return in, out, c.Wait, c.Start()
	}
	bad := errors.New("not on the list")
	table := NFTTable{Name: "bridge lab", Chain: "pre", Host: "lab-host", Check: func(cmd string) error {
		if strings.Contains(cmd, "jump") {
			return bad
		}
		return nil
	}}
	n, err := AttachNFT(t.Context(), start, table, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	release, err := n.Hold("unblock", holdMatch)
	if want := `replace rule bridge lab pre handle 1 ` + holdMatch + ` counter comment "dravoip:unblock"`; err != nil || release != want {
		t.Errorf("Hold = %q, %v; want %q", release, err, want)
	}
	if in, err := n.Inject("block", "port-block", "add rule bridge lab pre jump x"); err != nil || in.Observed || in.NotObservedReason != bad.Error() {
		t.Errorf("Inject of a command Check refuses = %+v, %v", in, err)
	}
	if in, _ := n.Inject("unblock", "unblock", release); in.Host != "lab-host" || in.Clock != "CLOCK_REALTIME@lab-host" {
		t.Errorf("Inject host %s, clock %s; want the table's", in.Host, in.Clock)
	}
	_, _ = n.Counter("unblock")
	if _, err := n.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	want := "prep add rule bridge lab pre " + holdMatch + ` counter drop comment "dravoip:unblock"` + "\ninject unblock " + release +
		"\nlist list table bridge lab\n"
	if string(b) != want {
		t.Errorf("nftclock got\n%s\nwant\n%s", b, want)
	}
}

func TestCounterParse(t *testing.T) {
	t.Setenv("LISTING", `table inet dravoip {
	chain in {
		type filter hook input priority filter; policy accept;
		ip saddr 10.77.10.21 udp dport 20000-20255 counter packets 412 bytes 82400 drop comment "dravoip:pre"
		ip saddr 10.77.10.21 udp dport 20000-20255 counter packets 7 bytes 1400 drop comment "dravoip:block"
	}
	chain out {
		type filter hook output priority filter; policy accept;
		ip daddr 10.77.10.22 udp sport 20000-20255 counter packets 150 bytes 30000 drop comment "dravoip:pre-block"
	}
}`)
	dir := t.TempDir()
	n := startNFT(t, fakeNftclock, dir)
	if got, err := n.Counter("block"); err != nil || got != 7 {
		t.Errorf("Counter(block) = %d, %v; want 7", got, err)
	}
	if got, err := n.Counter("pre"); err != nil || got != 412 {
		t.Errorf("Counter(pre) = %d, %v; want 412", got, err)
	}
	if got, err := n.Counter("pre-block"); err != nil || got != 150 {
		t.Errorf("Counter(pre-block) = %d, %v; want 150 from the out chain", got, err)
	}
	if _, err := n.Counter("other"); err == nil {
		t.Error("Counter(other): no error for a rule not listed")
	}
	if got := readings(t, dir, "block"); !strings.Contains(got, `counter packets 7 bytes 1400 drop comment "dravoip:block"`) {
		t.Errorf("readings lack the listing:\n%s", got)
	}
}

func TestPreBlockRule(t *testing.T) {
	for _, tc := range []struct{ variant, want string }{
		{"port-block", `add rule inet dravoip in ip saddr 10.77.10.21 udp dport 20000-20255 counter drop comment "dravoip:pre-block"`},
		{"stop-relay", `add rule inet dravoip out ip daddr 10.77.10.22 udp sport 20000-20255 counter drop comment "dravoip:pre-block"`},
	} {
		if got, err := PreBlockRule(topology.G0a(), m01, tc.variant); err != nil || got != tc.want {
			t.Errorf("PreBlockRule(%s) = %q, %v; want %q", tc.variant, got, err, tc.want)
		}
	}
	if _, err := PreBlockRule(topology.G0a(), m01, "kill"); err == nil {
		t.Error("PreBlockRule(kill): no error")
	}
	if _, err := PreBlockRule(topology.G0a(), Call{"ua-c", "ua-d", 20 * time.Second}, "stop-relay"); err == nil {
		t.Error("PreBlockRule of a call through relay-2: no error")
	}
}

func TestHalfBlockRule(t *testing.T) {
	got, err := HalfBlockRule(topology.G0a(), m01)
	want := `add rule inet dravoip in ip saddr 10.77.10.21 udp dport 20000-20255 numgen inc mod 2 == 0 counter drop comment "dravoip:block"`
	if err != nil || got != want {
		t.Errorf("HalfBlockRule = %q, %v; want %q", got, err, want)
	}
}

// TestAppendReadingsWriteError writes readings to /dev/full, where each
// write fails.
func TestAppendReadingsWriteError(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "injections"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/full", filepath.Join(dir, "injections", "block.readings.txt")); err != nil {
		t.Fatal(err)
	}
	n := &NFT{dir: dir}
	if err := n.appendReadings("block", []string{"inject block 1 2"}); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("appendReadings to /dev/full: %v, want ENOSPC", err)
	}
}
