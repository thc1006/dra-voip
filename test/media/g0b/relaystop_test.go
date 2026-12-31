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
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/util/jsonpath"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestRelayWatch(t *testing.T) {
	var pushed []string
	old := pushTool
	pushTool = func(_ context.Context, _ Deps, _ string, vm lab.VM, name, remote string) error {
		pushed = append(pushed, vm.Name, name, remote)
		return nil
	}
	t.Cleanup(func() { pushTool = old })
	f := &fakeVMs{t: t}
	f.answer = func(c vmCall) (string, string, error) {
		switch cmd := strings.Join(c.argv, " "); {
		case strings.Contains(cmd, "kubectl") && slices.Contains(c.argv, "get"):
			return relayPodJSON("u1", "r1", "containerd://c0ffee", "sha256:1"), "", nil
		case strings.HasPrefix(cmd, "sudo -n crictl inspect -o json c0ffee"):
			return `{"info": {"pid": 4242}}`, "", nil
		case cmd == "cat -- /proc/4242/stat":
			return "4242 (rtpengine) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 7777 0 0\n", "", nil
		case cmd == "cat -- /proc/4242/cmdline":
			return "rtpengine\x00--foreground\x00--interface=10.77.0.11!10.77.0.11\x00", "", nil
		case strings.HasPrefix(cmd, "sudo -n -- sh -c ") && strings.Contains(cmd, " sh /var/lib/dravoip/runs/20261207T120000Z-ab12-pidwatch/out.txt "+
			"/var/lib/dravoip/runs/20261207T120000Z-ab12-pidwatch/pidwatch -pid 4242 -timeout 50s "+
			"-polls /var/lib/dravoip/runs/20261207T120000Z-ab12-pidwatch/polls.txt -- rtpengine"):
			return "watching 4242\nexited 1000000000 1000200000\n", "", nil
		case cmd == "cat -- /var/lib/dravoip/runs/20261207T120000Z-ab12-pidwatch/polls.txt":
			return "1000000000 1000100000 running\n1000100000 1000200000 exited\n", "", nil
		}
		return "", "", nil
	}
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b()}
	rc := RunContext{RunID: "20261207T120000Z-ab12", Dir: t.TempDir()}
	w, err := watchRelay(t.Context(), d, rc, "relay-1", "relay-1", lab.Namespace, 50*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	in, err := w.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := runjson.Target{PID: 4242, StartTime: 7777, Cmdline: "rtpengine --foreground --interface=10.77.0.11!10.77.0.11"}
	if !in.Observed || in.Host != "worker-a" || *in.Target != want || in.EMax.Sub(*in.EMin) != 200*time.Microsecond {
		t.Errorf("stop %+v, target %+v; want observed on worker-a, target %+v", in, in.Target, want)
	}
	if !slices.Equal(pushed, []string{"worker-a", "pidwatch", "/var/lib/dravoip/runs/20261207T120000Z-ab12-pidwatch"}) {
		t.Errorf("pushed %q", pushed)
	}
	argvs := strings.Join(f.argvs(), "\n")
	for _, cmd := range []string{"delete pod relay-1 -n dravoip-g0b --wait=false", "rm -rf -- /var/lib/dravoip/runs/20261207T120000Z-ab12-pidwatch"} {
		if !strings.Contains(argvs, cmd) {
			t.Errorf("no %q in\n%s", cmd, argvs)
		}
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "injections", "stop.readings.txt")); err != nil || !strings.HasPrefix(string(b), "watching 4242\n") {
		t.Errorf("readings %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "injections", "stop-polls.readings.txt")); err != nil || !strings.HasSuffix(string(b), "1000200000 exited\n") {
		t.Errorf("polls %q, %v", b, err)
	}
}

func TestPushTool(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(filepath.Dir(exe), "pidwatch")
	if err := os.WriteFile(bin, []byte("pidwatch"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(bin) })
	f := newFSVMs(t)
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b()}
	vm, _ := d.Lab.VM("worker-a")
	dir := t.TempDir()
	if err := pushTool(t.Context(), d, dir, vm, "pidwatch", RunsDir+"/r1-tools"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(f.local(vm.Mgmt.String(), RunsDir+"/r1-tools/pidwatch"))
	if err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("pidwatch on the VM: %v, %v; want an executable", fi, err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("the run directory keeps %v", left)
	}
}

// TestWatchAndQuery checks that a call of M20 stop-relay, which watches
// relay-1 and queries both relays, pushes pidwatch and ngquery to
// worker-a and leaves nothing on the VMs.
func TestWatchAndQuery(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pidwatch", "ngquery"} {
		bin := filepath.Join(filepath.Dir(exe), name)
		if err := os.WriteFile(bin, []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(bin) })
	}
	fs := newFSVMs(t)
	exec := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "ssh" {
			switch cmd := strings.Join(unquote(t, argv[len(argv)-1]), " "); {
			case strings.Contains(cmd, "kubectl") && strings.Contains(cmd, " get "):
				return []byte(relayPodJSON("u1", "r1", "containerd://c0ffee", "sha256:1")), nil, nil
			case strings.HasPrefix(cmd, "sudo -n crictl inspect"):
				return []byte(`{"info": {"pid": 4242}}`), nil, nil
			case cmd == "cat -- /proc/4242/stat":
				return []byte("4242 (rtpengine) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 7777 0 0\n"), nil, nil
			case cmd == "cat -- /proc/4242/cmdline":
				return []byte("rtpengine\x00"), nil, nil
			case strings.Contains(cmd, "/pidwatch -pid 4242"):
				return []byte("watching 4242\n"), nil, nil
			}
		}
		return fs.exec(ctx, argv, stdin)
	}
	errUA := errors.New("the UAs start")
	d := Deps{Exec: exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b(), Now: time.Now,
		Sleep: func(context.Context, time.Duration) error { return errUA }}
	items := baseline.Items("g0b")
	it := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "M20" && it.Variant == "stop-relay" })]
	rc := RunContext{RunID: "r1", Dir: t.TempDir(), Item: &Item{Item: it}}
	if _, err := (labOps{d}).call(t.Context(), rc, m01, nil, nil); !errors.Is(err, errUA) {
		t.Fatalf("call: %v; want it to reach the UAs", err)
	}
	var pushed []string
	for _, l := range fs.log {
		if strings.HasPrefix(l, "scp ") && strings.Contains(l, "@10.78.0.11:") {
			pushed = append(pushed, path.Base(l))
		}
	}
	if !slices.Equal(pushed, []string{"pidwatch", "ngquery"}) {
		t.Errorf("pushed %q to worker-a, want pidwatch and ngquery", pushed)
	}
	for _, vm := range d.Lab.VMs {
		if left, _ := os.ReadDir(fs.local(vm.Mgmt.String(), RunsDir)); len(left) != 0 {
			t.Errorf("%s keeps %v in %s", vm.Name, left, RunsDir)
		}
	}
}

func TestStopRelaySetups(t *testing.T) {
	tp := topology.G0b()
	pre := `add rule bridge dravoip_lab pre iifname "lm-worker-a" ip saddr 10.77.0.11 ip daddr 10.77.0.22 udp sport 20000-20255 counter drop comment "dravoip:pre-block"`
	for _, tc := range []struct {
		caseID, variant string
		timed           []g0a.Timed
		duration        time.Duration
		calls           int
	}{
		{"M20", "stop-relay", []g0a.Timed{{After: 8 * time.Second, ID: "stop", Kind: "stop-relay"}}, 0, 2},
		{"T3", "no-stop", nil, 0, 1},
		{"T3", "late-stop", []g0a.Timed{{After: 18 * time.Second, ID: "stop", Kind: "stop-relay"}}, 0, 1},
		{"T4", "", []g0a.Timed{{After: 8 * time.Second, ID: "stop", Kind: "stop-relay"}}, 10 * time.Second, 1},
		{"T5", "stop-relay", []g0a.Timed{{After: 3 * time.Second, ID: "pre-block", Kind: "pre-block", Rule: pre},
			{After: 8 * time.Second, ID: "stop", Kind: "stop-relay"}}, 0, 1},
	} {
		it := &Item{Item: baseline.Item{CaseID: tc.caseID, Variant: tc.variant}}
		su, err := setupOf(it, tp, m01)
		if err != nil || !su.watch || !slices.Equal(su.timed, tc.timed) || su.duration != tc.duration || len(it.calls(m01)) != tc.calls {
			t.Errorf("%s %s: %+v, %d calls, %v; want watched, timed %+v, duration %v, %d calls",
				tc.caseID, tc.variant, su, len(it.calls(m01)), err, tc.timed, tc.duration, tc.calls)
		}
	}
	if err := lab.LintInjection(pre); err != nil {
		t.Error(err)
	}
	// pidwatch reads worker-a's clock in just the runs that watch relay-1.
	for _, it := range baseline.Items("g0b") {
		item := &Item{Item: it}
		if su, err := setupOf(item, tp, m01); err == nil && su.watch != (item.ExtraClock() != nil) {
			t.Errorf("%s %s: watch %v, extra clock %q", it.CaseID, it.Variant, su.watch, item.ExtraClock())
		}
	}
}

func TestSelfTest5(t *testing.T) {
	su, err := setupOf(&Item{Item: baseline.Item{CaseID: "selftest", Variant: "5"}}, topology.G0b(), m01)
	if err != nil || !slices.Equal(su.kamailio.OfferFlags, []string{"force-transcoding"}) ||
		!slices.Equal(su.timed, []g0a.Timed{{After: 5 * time.Second, ID: "query"}}) {
		t.Fatalf("setup %+v, %v; want force-transcoding and the query at 5 s", su, err)
	}
	f := &fakeVMs{t: t, answer: func(c vmCall) (string, string, error) { return "d6:result2:oke", "", nil }}
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b(), Now: time.Now}
	rc := RunContext{RunID: "r1", Dir: t.TempDir()}
	if err := queryRelay(t.Context(), d, rc, "/var/lib/dravoip/runs/r1-tools", m01, "call-7"); err != nil {
		t.Fatal(err)
	}
	if got := f.argvs(); len(got) != 1 || !strings.Contains(got[0], "/var/lib/dravoip/runs/r1-tools/ngquery -ng 10.77.0.11:25001 -call-id call-7") {
		t.Errorf("commands %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "ng/query-ua-a.bencode")); err != nil || string(b) != "d6:result2:oke" {
		t.Errorf("ng/query-ua-a.bencode: %q, %v", b, err)
	}
}

// TestQueryEveryCall checks that a baseline run of M01, crosstalk and M20
// but wrong-advertised-ip queries the relay of each call at 5 s, and a
// calibration run does not.
func TestQueryEveryCall(t *testing.T) {
	q := g0a.Timed{After: 5 * time.Second, ID: "query"}
	for _, p := range []runjson.Purpose{"baseline", "calibration"} {
		var queried []string
		for _, it := range baseline.Items("g0b") {
			item := &Item{Item: it, Purpose: p}
			su, err := setupOf(item, item.Topology(topology.G0b()), m01)
			if err != nil || !slices.IsSortedFunc(su.timed, func(a, b g0a.Timed) int { return int(a.After - b.After) }) {
				t.Errorf("%s %s %s: steps %+v, %v; want them in time order", p, it.CaseID, it.Variant, su.timed, err)
			}
			if slices.Contains(su.timed, q) && su.tool == "ngquery" {
				queried = append(queried, it.CaseID+" "+it.Variant)
			}
		}
		want := []string{"M01 ", "crosstalk different-relay", "crosstalk same-relay", "M20 port-block", "M20 stop-relay", "selftest 5"}
		if p == "calibration" {
			want = []string{"selftest 5"}
		}
		if !slices.Equal(queried, want) {
			t.Errorf("%s runs that query: %q, want %q", p, queried, want)
		}
	}
	// ua-c's call in crosstalk different-relay goes through relay-2, and
	// the run lists its reply and logs when the query went out.
	f := &fakeVMs{t: t, answer: func(c vmCall) (string, string, error) { return "d6:result2:oke", "", nil }}
	at := time.Date(2026, 12, 12, 10, 0, 5, 0, time.UTC)
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b(), Now: func() time.Time { return at }}
	rc := RunContext{RunID: "r1", Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "crosstalk", Variant: "different-relay"}}}
	if err := queryRelay(t.Context(), d, rc, "/tools", g0a.Call{Caller: "ua-c", Callee: "ua-d"}, "call-8"); err != nil {
		t.Fatal(err)
	}
	if got := f.argvs(); len(got) != 1 || !strings.Contains(got[0], "/tools/ngquery -ng 10.77.0.12:25001 -call-id call-8") {
		t.Errorf("commands %q, want ngquery of relay-2", got)
	}
	if sent, ok := g0a.QuerySent(rc.Dir, "call-8"); !ok || !sent.Equal(at) {
		t.Errorf("query of call-8 sent at %v, %v; want %v", sent, ok, at)
	}
	var files []string
	for _, e := range evidenceFiles(rc, m01, false) {
		if e.kind == "ng-query" {
			files = append(files, e.id)
		}
	}
	if want := []string{"ua-a-ng-query", "ua-c-ng-query"}; !slices.Equal(files, want) {
		t.Errorf("query replies %q, want %q", files, want)
	}
}

func TestSelfTest4b(t *testing.T) {
	su, err := setupOf(&Item{Item: baseline.Item{CaseID: "selftest", Variant: "4b"}}, topology.G0b(), m01)
	if err != nil || su.tool != "injector" || !slices.Equal(su.timed, []g0a.Timed{{After: 5 * time.Second, ID: "foreign", Kind: "foreign-rtp"}}) {
		t.Fatalf("setup %+v, %v; want the injector's foreign RTP at 5 s", su, err)
	}
	var calls []string
	d := Deps{Exec: func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		calls = append(calls, strings.Join(argv, " "))
		return []byte("sent 7 160 1000000000\nsent 8 320 1020000000\n"), nil, nil
	}, Lab: lab.G0b(), Topology: topology.G0b()}
	rc := RunContext{RunID: "r1", Dir: t.TempDir()}
	inv := sipmsg.Message{Body: []byte("v=0\r\no=- 1 1 IN IP4 10.77.0.21\r\ns=-\r\nc=IN IP4 10.77.0.21\r\nt=0 0\r\nm=audio 4000 RTP/AVP 0\r\n")}
	in, err := sendForeign(t.Context(), d, rc, inv, nil, 13*time.Second)
	if err != nil || !in.Observed || in.Host != lab.HostRole || in.Kind != "foreign-rtp" {
		t.Errorf("injection %+v, %v; want observed on %s", in, err, lab.HostRole)
	}
	bin, _ := lab.Tool("injector")
	want := "sudo -n -- ip netns exec dravoip-lab-injector " + bin + " foreign -from 10.77.0.25 -to 10.77.0.21:4000 -duration 13s"
	if !slices.Equal(calls, []string{want}) {
		t.Errorf("commands %q, want %q", calls, want)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "injections", "foreign.readings.txt")); err != nil || !strings.HasPrefix(string(b), "sent 7 ") {
		t.Errorf("readings %q, %v", b, err)
	}
	in, err = sendForeign(t.Context(), d, rc, sipmsg.Message{}, errors.New("no INVITE"), 13*time.Second)
	if err != nil || in.Observed || in.NotObservedReason != "no INVITE" || len(calls) != 1 {
		t.Errorf("without the offer: %+v, %v, commands %q; want it recorded as not sent", in, err, calls)
	}
}

// F05's UAs require SRTP, and its run injects at 5 s and asks the relay
// after that; it runs only on the G2 path.
func TestSetupF05(t *testing.T) {
	for v, kind := range map[string]runjson.InjectionKind{g0a.ReplayID: "replayed-srtp", g0a.WrongKeyID: "wrong-key-srtp"} {
		it := &Item{Item: baseline.Item{CaseID: "F05", Variant: v}}
		su, err := setupOf(it, topology.G0b(), m01)
		if err != nil || len(su.timed) != 2 || su.timed[0].ID != v || su.timed[0].Kind != kind || su.timed[1].ID != queryID || su.timed[1].After < su.timed[0].After+time.Second {
			t.Fatalf("%s: steps %+v, %v; want the injection of kind %s and then the query", v, su.timed, err, kind)
		}
		uas, err := uaRuns(topology.G0b(), RunContext{RunID: testRunID, Item: it}, m01)
		if err != nil {
			t.Fatal(err)
		}
		for _, ua := range uas {
			if !slices.Contains(ua.spec.Args, "--use-srtp=2") || !slices.Contains(ua.spec.Args, "--srtp-suite=AES_CM_128_HMAC_SHA1_80") {
				t.Errorf("%s, %s: arguments %q ask for no SRTP of the one suite", v, ua.name, ua.spec.Args)
			}
		}
		if _, err := runM01(t.Context(), &fakeOps{t: t}, testDeps(t, newLabFake(t)), RunContext{RunID: testRunID, Dir: t.TempDir(), Item: it}, m01); err == nil || !strings.Contains(err.Error(), "only on the G2 path") {
			t.Errorf("%s off the G2 path: %v, want it refused", v, err)
		}
	}
}

// M01-DTLS's UAs run the pjsua with OpenSSL and require DTLS-SRTP; it runs
// only on the G2 path, and not in a lab whose build has no such image.
func TestSetupDTLS(t *testing.T) {
	f := newLabFake(t)
	d := testDeps(t, f)
	rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "M01"}}}
	plain, perr := uaRuns(topology.G0b(), rc, m01)
	rc.Item = &Item{Item: baseline.Item{CaseID: "M01-DTLS"}}
	uas, err := uaRuns(topology.G0b(), rc, m01)
	if err = errors.Join(perr, err); err != nil || len(uas) != 2 || len(plain) != 2 {
		t.Fatalf("UAs %+v, M01's %+v, %v; want two each", uas, plain, err)
	}
	for i, ua := range uas {
		m01 := plain[i].spec.Args
		want := slices.Insert(slices.Clone(m01), slices.Index(m01, "/out")+1, "--use-srtp=2", "--srtp-secure=0", "--srtp-keying=1")
		if ua.spec.Image != g0a.PjsuaDTLSImage || !slices.Equal(ua.spec.Args, want) {
			t.Errorf("%s: image %s, arguments %q; want pjsua-dtls with %q", ua.name, ua.spec.Image, ua.spec.Args, want)
		}
	}
	if _, err := runM01(t.Context(), &fakeOps{t: t}, d, rc, m01); err == nil || !strings.Contains(err.Error(), "only on the G2 path") {
		t.Errorf("off the G2 path: %v, want it refused", err)
	}
	if bad := (labOps{d}).checkImages(t.Context(), rc, m01); !strings.Contains(strings.Join(bad, "\n"), g0a.PjsuaDTLSImage) {
		t.Errorf("a build without pjsua-dtls: %q, want its image refused", bad)
	}
	d.Build.Images = []lab.ImageRef{{Name: "pjsua", Ref: g0a.PjsuaImage, ConfigDigest: cfgOld}, {Name: "pjsua-dtls", Ref: g0a.PjsuaDTLSImage, ConfigDigest: cfgRelay}}
	ref := func(s string) runjson.ID { return runjson.ID(s) }
	got, _, err := processes(d, m01, rc.Item, ref)
	if err != nil || len(got) != 2 || got[0].Image != cfgRelay || got[1].Image != cfgRelay {
		t.Errorf("UAs of run.json %+v, %v; want image %s", got, err, cfgRelay)
	}
	// The containers must run that image, not pjsua's.
	f.answer = func(_ string, argv []string) (string, error, bool) {
		cmd := strings.Join(argv, " ")
		if strings.Contains(cmd, "container inspect") {
			return strings.TrimPrefix(cfgOld, "sha256:") + "\n", nil, true
		}
		return "", nil, strings.Contains(cmd, "podman")
	}
	if _, err := (labOps{d}).call(t.Context(), rc, m01, nil, nil); err == nil || !strings.Contains(err.Error(), "want "+cfgRelay) {
		t.Errorf("a UA on pjsua's image: %v, want it refused", err)
	}
	// run.json needs the SBOM of each image in the build, in any run.
	if !slices.Contains(evidenceFiles(RunContext{}, m01, false), fileEntry{"pjsua-dtls-sbom", "sbom", "images/pjsua-dtls/sbom.txt"}) {
		t.Error("the files of an M01 run lack pjsua-dtls's SBOM")
	}
}

// TestInjectSRTP runs the injector as an F05 run does, along the caller's
// last RTP to the relay that Kamailio picked.
func TestInjectSRTP(t *testing.T) {
	from, to := netip.MustParseAddrPort("10.77.0.21:4000"), netip.MustParseAddrPort("10.77.0.12:2880")
	pcap := filepath.Join(t.TempDir(), "bridge.pcap")
	pcaptest.WriteUDP(t, pcap, []capture.UDP{{At: time.Unix(1, 0), Src: from, Dst: to, Payload: []byte{0x80, 0, 0, 9, 0, 0, 0, 160, 0, 0, 0, 7, 0xff}}})
	top := g2Topology()
	bin, _ := lab.Tool("injector")
	for variant, want := range map[string]string{
		g0a.ReplayID:   " replay -pcap " + pcap + " -from 10.77.0.21:4000 -to 10.77.0.12:2880 -first 150 -count 50",
		g0a.WrongKeyID: " forge -wrong-key -from 10.77.0.21:4000 -to 10.77.0.12:2880 -ssrc 7 -seq 9 -ts 160 -duration 1s -freq ",
	} {
		var calls []string
		d := Deps{Exec: func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
			calls = append(calls, strings.Join(argv, " "))
			return []byte("sent 9 160 1000000000\nsent 10 320 1020000000\n"), nil, nil
		}, Lab: lab.G0b(), Topology: top}
		rc := RunContext{RunID: "r1", Dir: t.TempDir()}
		args, err := g0a.SRTPInjectArgs(t.Context(), pcap, pcap, top, m01, variant, nil)
		in, ierr := inject(t.Context(), d, rc, variant, g0a.F05Kinds[variant], args, err)
		if err != nil || ierr != nil || !in.Observed || in.Kind != g0a.F05Kinds[variant] || in.Host != lab.HostRole {
			t.Errorf("%s: injection %+v, %v, %v; want observed on %s", variant, in, err, ierr, lab.HostRole)
		}
		if len(calls) != 1 || !strings.HasPrefix(calls[0], "sudo -n -- ip netns exec dravoip-lab-injector "+bin+want) {
			t.Errorf("%s: commands %q, want the injector with%s", variant, calls, want)
		}
		if _, err := os.Stat(filepath.Join(rc.Dir, "injections", variant+".readings.txt")); err != nil {
			t.Error(err)
		}
	}
}

// The dtls of M19 and of NG15 runs as M01-DTLS does, and 8 s after the connect
// its caller offers PCMA alone; some 20 s of the call are left then.
func TestCallReoffers(t *testing.T) {
	rc := RunContext{RunID: testRunID, Dir: t.TempDir()}
	for _, id := range []string{"M19", "NG15"} {
		rc.Item = &Item{Item: baseline.Item{CaseID: id, Variant: "dtls"}}
		su, err := setupOf(rc.Item, topology.G0b(), m01)
		if err != nil || !slices.Equal(su.srtp, g0a.DTLSArgs) || su.duration != 30*time.Second || len(su.timed) != 1 || su.timed[0].After != 8*time.Second {
			t.Fatalf("%s: setup %+v, %v; want DTLS-SRTP, 30 s and one step at 8 s", id, su, err)
		}
	}
	udps, _, err := capture.ReadUDP(g2SIPNG)
	if err != nil {
		t.Fatal(err)
	}
	pcap := filepath.Join(rc.Dir, "capture", "bridge.pcap")
	if err := os.MkdirAll(filepath.Dir(pcap), 0o755); err != nil {
		t.Fatal(err)
	}
	pcaptest.WriteUDP(t, pcap, udps)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var offered string
	d := testDeps(t, newLabFake(t))
	d.G2, d.Topology = true, g2Topology()
	d.Build.Images = []lab.ImageRef{{Ref: g0a.PjsuaDTLSImage, ConfigDigest: cfgOld}}
	d.Exec = func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		switch cmd := strings.Join(argv, " "); {
		case strings.Contains(cmd, "PCMA"):
			offered = cmd
			cancel() // the rest of the call is not under test
		case strings.Contains(cmd, "inspect"):
			return []byte(cfgOld + "\n"), nil, nil
		case strings.Contains(cmd, "/stat"):
			return []byte(statLine(1, "pjsua", 20, 1)), nil, nil
		}
		return nil, nil, nil
	}
	_, err = labOps{d}.call(ctx, rc, m01, nil, nil)
	const how = ` 'dravoip-g0b-ua-a' 'sh' '-c' 'printf '\''Cp\nPCMA 255\nCp\nPCMU 0\nv\n'\'' > /run/pjsua/stdin'`
	if !strings.Contains(offered, " dravoip@10.78.0.21 -- ") || !strings.HasSuffix(offered, how) {
		t.Errorf("PCMA offered by %q, want on ua-1 %q; call: %v", offered, how, err)
	}
}

// TestCallInjectsSRTP drives F05's call up to its injector.
func TestCallInjectsSRTP(t *testing.T) {
	push := pushTool
	t.Cleanup(func() { pushTool = push })
	pushTool = func(context.Context, Deps, string, lab.VM, string, string) error { return nil }
	udps, _, err := capture.ReadUDP(g2SIPNG)
	if err != nil {
		t.Fatal(err)
	}
	from, to := netip.MustParseAddrPort("10.77.0.21:4000"), netip.MustParseAddrPort("10.77.0.11:1940")
	udps = append(udps, capture.UDP{At: udps[len(udps)-1].At, Src: from, Dst: to, Payload: []byte{0x80, 0, 0, 9, 0, 0, 0, 160, 0, 0, 0, 7, 0xff}})
	for _, variant := range []string{g0a.ReplayID, g0a.WrongKeyID} {
		rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "F05", Variant: variant}}}
		pcap := filepath.Join(rc.Dir, "capture", "bridge.pcap")
		if err := os.MkdirAll(filepath.Dir(pcap), 0o755); err != nil {
			t.Fatal(err)
		}
		pcaptest.WriteUDP(t, pcap, udps)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var injected string
		d := testDeps(t, newLabFake(t))
		d.G2, d.Topology = true, g2Topology()
		d.Build.Images = []lab.ImageRef{{Ref: g0a.PjsuaImage, ConfigDigest: cfgOld}}
		d.Exec = func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
			switch cmd := strings.Join(argv, " "); {
			case strings.Contains(cmd, "/injector "):
				injected = cmd
				cancel() // the rest of the call is not under test
			case strings.Contains(cmd, "inspect"):
				return []byte(cfgOld + "\n"), nil, nil
			case strings.Contains(cmd, "/stat"):
				return []byte(statLine(1, "pjsua", 20, 1)), nil, nil
			}
			return nil, nil, nil
		}
		_, err := labOps{d}.call(ctx, rc, m01, nil, nil)
		if !strings.Contains(injected, "-from 10.77.0.21:4000 -to 10.77.0.11:1940") {
			t.Errorf("%s: the injector ran as %q, want it on the caller's leg; call: %v", variant, injected, err)
		}
	}
}

// On the G2 path a call's query and M20's port block go to the relay that
// Kamailio chose, not to the one of the caller's set.
func TestCallActsOnPick(t *testing.T) {
	push := pushTool
	t.Cleanup(func() { pushTool = push })
	pushTool = func(context.Context, Deps, string, lab.VM, string, string) error { return nil }
	fakeNftclockBeside(t)
	for _, tc := range []struct {
		item baseline.Item
		want string
	}{
		{baseline.Item{CaseID: "M01", Query: true}, "10.78.0.11: /var/lib/dravoip/runs/" + testRunID + "-tools/ngquery -ng 10.77.0.11:16450 "},
		{baseline.Item{CaseID: "M20", Variant: "port-block"}, "ip daddr 10.77.0.11 udp dport 1938-2361 counter drop"},
	} {
		rc := RunContext{RunID: testRunID, Dir: g2RunDir(t), Item: &Item{Item: tc.item}}
		rules := filepath.Join(t.TempDir(), "rules")
		hostCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", "-c", "tee "+rules+" | { "+fakeHostNftclock+"; }")
		}
		var asked string
		d := testDeps(t, newLabFake(t))
		d.G2, d.Topology = true, g2Topology()
		d.Build.Images = []lab.ImageRef{{Ref: g0a.PjsuaImage, ConfigDigest: cfgOld}}
		d.Exec = func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
			switch cmd := strings.Join(argv, " "); {
			case strings.Contains(cmd, "/ngquery"):
				_, host, _ := strings.Cut(argv[len(argv)-3], "@")
				asked = host + ": " + strings.Join(unquote(t, argv[len(argv)-1]), " ")
			case strings.Contains(cmd, "inspect"):
				return []byte(cfgOld + "\n"), nil, nil
			case strings.Contains(cmd, "/stat"):
				return []byte(statLine(1, "pjsua", 20, 1)), nil, nil
			}
			return nil, nil, nil
		}
		_, err := labOps{d}.call(t.Context(), rc, m01, nil, nil)
		loaded, _ := os.ReadFile(rules)
		if !strings.Contains(asked+string(loaded), tc.want) {
			t.Errorf("%s: query %q, rules %q; want %q; call: %v", tc.item.CaseID, asked, loaded, tc.want, err)
		}
	}
}

// On the G2 path M20's stop-relay ends the rtpengine of the relay that
// Kamailio chose for ua-a's call, on that relay's VM.
func TestCallStopsPick(t *testing.T) {
	rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "M20", Variant: "stop-relay"}}}
	gt := g2Topology()
	d, f := apartLab(t, rc, gt.Relays[1], gt.Relays[0])
	for i, r := range gt.Relays {
		d.Topology.Relays[i].PodUID = "uid-" + r.Name
	}
	// A call that sends no SIGTERM waits for its end for minutes.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	uas := f.answer
	f.answer = func(where string, argv []string) (string, error, bool) {
		switch cmd := strings.Join(argv, " "); {
		case strings.Contains(cmd, "get pods -A -o jsonpath=") && strings.Contains(cmd, `"uid-relay-1"`):
			return "voip-ns1 relay-1", nil, true
		case strings.Contains(cmd, "get pod relay-1 -n voip-ns1 -o json"):
			return relayPodJSON("uid-relay-1", "relay-1", "containerd://c0ffee", "sha256:1"), nil, true
		case strings.HasPrefix(cmd, "sudo -n crictl inspect"):
			return `{"info": {"pid": 4242}}`, nil, true
		case strings.HasSuffix(cmd, "/children"):
			return "4250", nil, true
		case strings.HasSuffix(cmd, "/comm"):
			return "rtpengine\n", nil, true
		case cmd == "cat -- /proc/4242/stat":
			return statLine(4242, "voip-relay", 20, 1), nil, true
		case cmd == "cat -- /proc/4250/stat":
			return statLine(4250, "rtpengine", 20, 1), nil, true
		case strings.HasSuffix(cmd, "/cmdline"):
			return "rtpengine\x00", nil, true
		case strings.HasSuffix(cmd, "/out.txt"):
			return "watching 4250\n", nil, true
		case strings.Contains(cmd, "/pidwatch -pid 4250 "):
			<-ctx.Done()
			return "watching 4250\nexited 1 2\n", nil, true
		case strings.Contains(cmd, termIfStarted):
			cancel() // the rest of the call is not under test
			return "", nil, true
		}
		return uas(where, argv)
	}
	_, err := labOps{d}.call(ctx, rc, m01, nil, nil)
	if got := f.called(termIfStarted); len(got) != 1 || !strings.HasPrefix(got[0], "worker-a: sudo -n -- sh -c ") || !strings.Contains(got[0], " sh 4250 ") {
		t.Errorf("SIGTERM by %q, want one to 4250 on worker-a; call: %v", got, err)
	}
}

func TestMarks(t *testing.T) {
	var calls []string
	d := Deps{Exec: func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		calls = append(calls, strings.Join(argv, " "))
		return []byte("mark " + argv[len(argv)-1] + " 1000 2000\n"), nil, nil
	}, Lab: lab.G0b(), Topology: topology.G0b()}
	rc := RunContext{RunID: "r1", Dir: t.TempDir()}
	for _, s := range []side{"before", "after"} {
		if err := (labOps{d}).mark(t.Context(), rc, s); err != nil {
			t.Fatal(err)
		}
	}
	ms, err := readMarkers(rc.Dir)
	var ids []string
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	want := []string{"mark-before", "mark-before-ua-a", "mark-before-ua-b", "mark-before-ua-c", "mark-before-ua-d",
		"mark-after", "mark-after-ua-a", "mark-after-ua-b", "mark-after-ua-c", "mark-after-ua-d"}
	if err != nil || !slices.Equal(ids, want) || ms[9].Side != "after" || ms[9].SentAt.UnixNano() != 1000 {
		t.Errorf("markers %+v, %v; want IDs %q", ms, err, want)
	}
	bin, _ := lab.Tool("injector")
	prefix := "sudo -n -- ip netns exec dravoip-lab-injector " + bin + " mark -from 10.77.0.25 -to "
	if len(calls) != 10 || calls[0] != prefix+"10.77.0.11:9 -run r1 -when before" || calls[2] != prefix+"10.77.0.22:9 -run r1 -when before" {
		t.Errorf("commands %q; want marks to relay-1 and each UA from the injection point", calls)
	}
	// The marks to relay-1 leave the injection point on no UA VM's tap, so
	// ua-2's tap, ua-b's VM, carries only the marks sent to its UAs.
	sent := func(s side) capture.UDP {
		return capture.UDP{Src: netip.MustParseAddrPort("10.77.0.25:40000"), Dst: netip.MustParseAddrPort("10.77.0.22:9"),
			Payload: []byte("dra-voip mark r1 " + string(s))}
	}
	for name, tc := range map[string]struct {
		udps []capture.UDP
		seen int
	}{"no mark on the tap": {nil, 0}, "marks to ua-b": {[]capture.UDP{sent("before"), sent("after")}, 2}} {
		n := 0
		for _, m := range g0a.SeenMarkers(ms, tc.udps, topology.G0b()) {
			if m.SeenAt != nil {
				n++
			}
		}
		if n != tc.seen {
			t.Errorf("%s: %d sides seen on ua-b's tap, want %d", name, n, tc.seen)
		}
	}
}

func TestEvidenceWrongIP(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.CallEnd = s.End.Add(-10 * time.Second)
	fakeBridgeCalls(t, new([]string))
	items := baseline.Items("g0b")
	it := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "T6" && it.Variant == "wrong-ip-no-auto-rec" })]
	s.Item = &Item{Item: it, Seed: 7, OracleSHA256: strings.Repeat("e", 64)}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || len(r.Relays) != 2 || !slices.Contains(r.Relays[0].Argv, "--interface=10.77.0.11!192.0.2.1") ||
		!slices.Contains(r.Relays[1].Argv, "--interface=10.77.0.12!10.77.0.12") {
		t.Errorf("relays %+v, %v; want relay-1 advertising 192.0.2.1", r.Relays, err)
	}
}

// kubectlJSONPath is what kubectl -o arg, a jsonpath, prints of doc.
func kubectlJSONPath(t *testing.T, arg, doc string) string {
	t.Helper()
	var v any
	err := json.Unmarshal([]byte(doc), &v)
	j := jsonpath.New("").AllowMissingKeys(true)
	if err == nil {
		err = j.Parse(strings.TrimPrefix(arg, "jsonpath="))
	}
	var out strings.Builder
	if err == nil {
		err = j.Execute(&out, v)
	}
	if err != nil {
		t.Errorf("kubectl -o %s: %v", arg, err)
	}
	return out.String()
}

// On the G2 path M20's stop-relay sends SIGTERM to the rtpengine child of
// voip-relay in the relay Kamailio chose, found in its Pod's namespace,
// and does not delete the Pod, which would drain the relay.
func TestWatchPickG2(t *testing.T) {
	old := pushTool
	pushTool = func(context.Context, Deps, string, lab.VM, string, string) error { return nil }
	t.Cleanup(func() { pushTool = old })
	podOf := func(id string, restarts int) string {
		return `{"metadata":{"name":"relay-3","uid":"u1"},"spec":{"initContainers":[{"name":"install","image":"r@sha256:1"}],` +
			`"containers":[{"name":"relay","image":"e@sha256:2"}]},"status":{"initContainerStatuses":[{"name":"install","containerID":"containerd://i1"}],` +
			`"containerStatuses":[{"name":"relay","containerID":"containerd://` + id + `","restartCount":` + strconv.Itoa(restarts) + `}]}}`
	}
	pod := podOf("c0ffee", 0)
	// The Pod with the topology's name of the relay is another one.
	pods, start := `{"items":[{"metadata":{"name":"relay-1","namespace":"voip-ns1","uid":"u0"}},`+
		`{"metadata":{"name":"relay-3","namespace":"voip-ns1","uid":"u1"}}]}`, "7777"
	// Go forked rtpengine from another thread than voip-relay's main one.
	children := map[string]string{"4242": "", "4243": "4250 4260"}
	relayLog, logErr := "msg=\"rtpengine started\" pid=4250\n", error(nil)
	// pidwatch prints "watching" only at the third read of its output, and
	// runs until the SIGTERM.
	var reads atomic.Int32
	killed := make(chan struct{})
	f := &fakeVMs{t: t}
	f.answer = func(c vmCall) (string, string, error) {
		switch cmd := strings.Join(c.argv, " "); {
		case strings.HasSuffix(cmd, "/out.txt"):
			if reads.Add(1) < 3 {
				return "", "", nil
			}
			return "watching 4250\n", "", nil
		case strings.Contains(cmd, "/pidwatch -pid 4250 "):
			<-killed
			return "watching 4250\nexited 1 2\n", "", nil
		case strings.Contains(cmd, "get pods -A -o jsonpath="):
			return kubectlJSONPath(t, c.argv[len(c.argv)-1], pods), "", nil
		case strings.Contains(cmd, "get pod relay-3 -n voip-ns1 -o json"):
			return pod, "", nil
		case strings.Contains(cmd, "logs relay-3 -n voip-ns1 -c relay"):
			return relayLog, "", logErr
		case strings.HasPrefix(cmd, "sudo -n crictl inspect -o json c0ffee"):
			return `{"info": {"pid": 4242}}`, "", nil
		case cmd == "cat -- /proc/4242/stat":
			return "4242 (voip-relay) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 7000 0 0\n", "", nil
		case cmd == "cat -- /proc/4242/cmdline":
			return "/run/voip-relay/voip-relay\x00run\x00", "", nil
		case cmd == "cat -- /proc/4242/task/4242/children":
			return children["4242"], "", nil
		case cmd == "sh -c cat /proc/4242/task/*/children":
			return children["4242"] + " " + children["4243"], "", nil
		case strings.HasPrefix(cmd, "sudo -n -- sh -c "+termIfStarted+" sh 4250 "):
			// termIfStarted's check, against the process's start time now.
			if !strings.HasSuffix(cmd, " "+start) {
				return "", "start time", errors.New("exit status 3")
			}
			close(killed)
			return "", "", nil
		case cmd == "cat -- /proc/4250/comm":
			return "rtpengine\n", "", nil
		case cmd == "cat -- /proc/4260/comm":
			return "sh\n", "", nil
		case cmd == "cat -- /proc/4250/stat":
			return "4250 (rtpengine) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 " + start + " 0 0\n", "", nil
		case cmd == "cat -- /proc/4250/cmdline":
			return "rtpengine\x00--foreground\x00", "", nil
		}
		return "", "", nil
	}
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: g2Topology(), G2: true, Now: time.Now,
		Sleep: func(context.Context, time.Duration) error { return nil }}
	for i := range d.Topology.Relays {
		if d.Topology.Relays[i].Name == "relay-1" {
			d.Topology.Relays[i].PodUID = "u1"
		}
	}
	rc := RunContext{RunID: "20261217T043437Z-5a5a", Dir: g2RunDir(t)}
	w, err := watchPick(t.Context(), d, rc, m01, 50*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	argvs := strings.Join(f.argvs(), "\n")
	if w.vm.Name != "worker-a" || w.parent.PID != 4242 || w.target.PID != 4250 || w.target.StartTime != 7777 ||
		!strings.Contains(argvs, "sudo -n -- sh -c "+termIfStarted+" sh 4250 7777") || strings.Contains(argvs, "delete pod") {
		t.Errorf("watch on %s of pid %d under %d; commands\n%s\nwant SIGTERM to 4250 on worker-a and no Pod deleted",
			w.vm.Name, w.target.PID, w.parent.PID, argvs)
	}
	if n := reads.Load(); n != 3 {
		t.Errorf("SIGTERM after %d reads of pidwatch's output, want 3", n)
	}
	// A process that got the pid later gets no SIGTERM.
	start = "8888"
	if err := w.stop(t.Context()); err == nil {
		t.Error("stop of a process with another start time passed")
	}
	start = "7777"
	// One start in the same container is no restart; the record keeps it.
	if _, err := w.end(t.Context()); err != nil {
		t.Errorf("no restart: end %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(rc.Dir, "injections", g0a.StopID+"-restart.json")); err != nil ||
		!strings.Contains(string(got), `"rtpengineStarted": 1`) || !strings.Contains(string(got), `"containerID": "containerd://c0ffee"`) {
		t.Errorf("restart record %s, %v", got, err)
	}
	pod = strings.Replace(podOf("c0ffee", 0), `"uid":"u1"`, `"uid":"u1","deletionTimestamp":"2026-12-18T00:00:00Z"`, 1)
	if c, _, err := readRelayContainer(t.Context(), d, "relay-3", "voip-ns1"); err != nil || !c.PodDeleting {
		t.Errorf("Pod with a deletionTimestamp: %+v, %v", c, err)
	}
	pod = podOf("c0ffee", 0)
	for _, name := range []string{"pod-watch.json", "pod-end.json"} {
		if got, err := os.ReadFile(filepath.Join(rc.Dir, "injections", g0a.StopID+"-"+name)); err != nil || !strings.Contains(string(got), `"containerd://c0ffee"`) {
			t.Errorf("%s: %s, %v; want the whole Pod", name, got, err)
		}
	}
	// A log that cannot be read, no start or a second one, a new
	// container, or a Pod being deleted or restarted at the stop voids the
	// run.
	before := w.before
	for name, set := range map[string]func(){
		"log read fails":    func() { logErr = errors.New("no log") },
		"no start":          func() { relayLog = "" },
		"second start":      func() { relayLog += relayLog },
		"new container":     func() { pod = podOf("c0ffef", 0) },
		"deleting at stop":  func() { w.before.PodDeleting = true },
		"restarted at stop": func() { w.before.RestartCount, pod = 1, podOf("c0ffee", 1) },
	} {
		set()
		if _, err := w.end(t.Context()); err == nil || !strings.Contains(err.Error(), "void") {
			t.Errorf("%s: end %v, want the run void", name, err)
		}
		pod, relayLog, logErr, w.before = podOf("c0ffee", 0), "msg=\"rtpengine started\" pid=4250\n", nil, before
	}
	// Without its Pod, or without one rtpengine child, no relay is stopped.
	all := pods
	pods = `{"items":[{"metadata":{"name":"relay-1","namespace":"voip-ns1","uid":"u0"}}]}`
	if _, err := watchPick(t.Context(), d, rc, m01, 50*time.Second); err == nil {
		t.Error("no Pod with the relay's UID: watchPick passed")
	}
	pods = all
	for _, children["4243"] = range []string{"4260", "4250 4250"} {
		if _, err := watchPick(t.Context(), d, rc, m01, 50*time.Second); err == nil {
			t.Errorf("children %q: watchPick passed", children["4243"])
		}
	}
}

// A pidwatch that never prints "watching" holds the SIGTERM back for
// 10 s, then the stop fails without it.
func TestWatchingTimeout(t *testing.T) {
	f := &fakeVMs{t: t}
	f.answer = func(vmCall) (string, string, error) { return "", "", nil }
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	start := now
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), G2: true, Now: func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }}
	w := &relayWatch{d: d, pod: "relay-1", vm: lab.VM{Name: "worker-a"}, tools: "/var/lib/dravoip/runs/r1-pidwatch",
		target: runjson.Target{PID: 4250, StartTime: 7777}, done: make(chan struct{})}
	err := w.stop(t.Context())
	if err == nil || !strings.Contains(err.Error(), "within 10 s") || now.Sub(start) != 10*time.Second {
		t.Errorf("stop: %v after %v, want the 10 s timeout", err, now.Sub(start))
	}
	if argvs := strings.Join(f.argvs(), "\n"); strings.Contains(argvs, "kill") {
		t.Errorf("SIGTERM sent without the watch:\n%s", argvs)
	}
}

// termIfStarted signals a process only while it has the start time given.
func TestTermIfStarted(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := strconv.Itoa(cmd.Process.Pid)
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	var start uint64
	if err == nil {
		start, err = proc.StartTicks(stat)
	}
	if err != nil {
		t.Fatal(err)
	}
	term := func(start uint64) error {
		return exec.Command("sh", "-c", termIfStarted, "sh", pid, strconv.FormatUint(start, 10)).Run()
	}
	if err := term(start + 1); err == nil {
		t.Fatal("another start time: SIGTERM sent")
	}
	if err := term(start); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || !strings.Contains(err.Error(), "terminated") {
		t.Errorf("sleep ended with %v, want SIGTERM", err)
	}
}

// On the G2 path ngquery goes once to every relay's VM: the relay is known only
// once Kamailio sent the call's offer.
func TestQueryToolsG2(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(filepath.Dir(exe), "ngquery")
	if err := os.WriteFile(bin, []byte("ngquery"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(bin) })
	errUA := errors.New("the UAs start")
	items := baseline.Items("g0b")
	it := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "M01" })]
	// Off the G2 path ua-a's call goes to relay-1 on worker-a only.
	for _, g2 := range []bool{true, false} {
		fs := newFSVMs(t)
		d := Deps{Exec: fs.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b(), Now: time.Now, G2: g2,
			Sleep: func(context.Context, time.Duration) error { return errUA }}
		want := []string{"10.78.0.11"}
		if g2 {
			d.Topology, want = g2Topology(), []string{"10.78.0.11", "10.78.0.12"}
			// A second relay on worker-a.
			d.Topology.Relays = append(d.Topology.Relays, topology.Relay{Host: topology.Host{Name: "relay-1-set-391061"}})
		}
		rc := RunContext{RunID: "r1", Dir: t.TempDir(), Item: &Item{Item: it}}
		if _, err := (labOps{d}).call(t.Context(), rc, m01, nil, nil); !errors.Is(err, errUA) {
			t.Fatalf("G2 %t: call: %v; want it to reach the UAs", g2, err)
		}
		var pushed []string
		for _, l := range fs.log {
			if strings.HasPrefix(l, "scp ") && path.Base(l) == "ngquery" {
				for _, vm := range []string{"10.78.0.11", "10.78.0.12"} {
					if strings.Contains(l, "@"+vm+":") {
						pushed = append(pushed, vm)
					}
				}
			}
		}
		slices.Sort(pushed)
		if !slices.Equal(pushed, want) {
			t.Errorf("G2 %t: ngquery pushed to %q, want %q", g2, pushed, want)
		}
	}
}
