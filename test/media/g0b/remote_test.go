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
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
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
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// localVM runs an ssh argv's remote command with the local sh, in a
// directory holding files a remote shell would glob --dis-codec=* and lr
// onto. Its PATH has only sh, sudo as the given script and the stubs.
func localVM(t *testing.T, sudo string) lab.Exec {
	dir, bin := t.TempDir(), t.TempDir()
	for _, n := range []string{"--dis-codec=x", "lr"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\n"+sudo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", filepath.Join(bin, "sh")); err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		if argv[0] != "ssh" || argv[len(argv)-2] != "--" || !strings.HasSuffix(argv[len(argv)-3], "@10.78.0.21") {
			t.Fatalf("not ssh to ua-1: %q", argv)
		}
		c := exec.CommandContext(ctx, "sh", "-c", argv[len(argv)-1])
		c.Dir, c.Env = dir, append(os.Environ(), "PATH="+bin+":"+stubDir)
		var stdout, stderr bytes.Buffer
		c.Stdout, c.Stderr = &stdout, &stderr
		err := c.Run()
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			err = &lab.ExitError{Code: exit.ExitCode(), Stderr: stderr.String()}
		}
		return stdout.Bytes(), stderr.Bytes(), err
	}
}

// echoSudo passes sudo -n -l and prints the argv of any other command,
// NUL-separated, in place of running it.
const echoSudo = `[ "$1" = -n ] || exit 3
shift
[ "$1" = -l ] && exit 0
printf '%s\0' "$@" > "$OUT"
`

func TestRemoteUAArgvSurvivesShell(t *testing.T) {
	out := filepath.Join(t.TempDir(), "argv")
	t.Setenv("OUT", out)
	tp := topology.G0b()
	args, err := g0a.CallerArgs(tp, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ua, _ := tp.UA("ua-a")
	vm, _ := lab.G0b().HostOf("ua-a")
	rt := RemoteRuntime(localVM(t, echoSudo), testSSH(t), vm.Mgmt)
	if err := rt.Start(t.Context(), UASpec(tp, ua, testRunID, args)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	got := strings.Split(string(bytes.TrimSuffix(b, []byte{0})), "\x00")
	if err != nil || got[0] != "podman" || !slices.Equal(got[len(got)-len(args):], args) {
		t.Errorf("command run by sudo %q, %v; want podman ... then %q", got, err, args)
	}
	for _, a := range []string{"--dis-codec=*", "--outbound=sip:10.77.0.10;lr"} {
		if !slices.Contains(got, a) {
			t.Errorf("remote argv lacks %q: %q", a, got)
		}
	}
}

// pjsua gets a UA's password on its VM; run.json, topology.json and the
// error of a UA that does not start do not.
func TestPasswordsNotRecorded(t *testing.T) {
	const secret = "zq-secret-7f3a"
	out := filepath.Join(t.TempDir(), "argv")
	t.Setenv("OUT", out)
	tp := g2Topology()
	tp.Registrar, tp.Realm = netip.MustParseAddr("10.77.0.40"), "voip.test"
	for i := range tp.UAs {
		tp.UAs[i].Auth = &topology.Auth{User: tp.UAs[i].Name, Password: secret}
	}
	it := &Item{Item: baseline.Item{CaseID: "M01"}}
	uas, err := uaRuns(tp, RunContext{RunID: testRunID, Item: it}, m01)
	if err != nil {
		t.Fatal(err)
	}
	caller := uas[slices.IndexFunc(uas, func(u uaRun) bool { return u.name == "ua-a" })].spec
	vm, _ := lab.G0b().HostOf("ua-a")
	err = RemoteRuntime(localVM(t, echoSudo+"exit 125\n"), testSSH(t), vm.Mgmt).Start(t.Context(), caller)
	if err == nil {
		t.Fatal("no error from a UA that does not start")
	}
	if b, rerr := os.ReadFile(out); rerr != nil || !strings.Contains(string(b), "\x00--password="+secret+"\x00") {
		t.Errorf("command run by sudo %q, %v; want the password", b, rerr)
	}
	d := testDeps(t, newLabFake(t))
	d.Topology = tp
	ps, _, perr := processes(d, m01, it, func(id string) runjson.ID { return runjson.ID(id) })
	if perr != nil || len(ps) != 2 {
		t.Fatalf("processes %+v, %v; want two UAs", ps, perr)
	}
	argv, perr := json.Marshal(ps)
	if perr != nil {
		t.Fatal(perr)
	}
	dir := g2RunDir(t)
	if _, err := chosenTopology(dir, tp, []g0a.Call{m01}, m01); err != nil {
		t.Fatal(err)
	}
	top, rerr := os.ReadFile(filepath.Join(dir, topologyFile))
	if rerr != nil || !strings.Contains(string(top), "voip.test") {
		t.Fatalf("topology.json %s, %v; want the realm", top, rerr)
	}
	for name, text := range map[string]string{"error": err.Error(), "run.json's UAs": string(argv), "topology.json": string(top)} {
		if strings.Contains(text, secret) {
			t.Errorf("%s has the password", name)
		}
		if name != "topology.json" && !strings.Contains(text, "--password=***") {
			t.Errorf("%s has no masked password: %s", name, text)
		}
	}
}

func TestRemoteRuntimeSudoFails(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	t.Setenv("RAN", ran)
	vm, _ := lab.G0b().HostOf("ua-a")
	failing := RemoteRuntime(localVM(t, `[ "$2" = -l ] && { echo "sudo: a password is required" >&2; exit 1; }
: > "$RAN"
`), testSSH(t), vm.Mgmt)
	ok, err := failing.Exists(t.Context(), "dravoip-g0b-ua-a")
	if ok || !errors.Is(err, ErrSudo) || !strings.Contains(err.Error(), "a password is required") {
		t.Errorf("Exists with a failing sudo = %v, %v; want ErrSudo, not a missing container", ok, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("podman ran after the sudo probe failed")
	}
	// podman itself exiting 1 still reads as no such container.
	absent := RemoteRuntime(localVM(t, `[ "$2" = -l ] && exit 0
exit 1
`), testSSH(t), vm.Mgmt)
	if ok, err := absent.Exists(t.Context(), "dravoip-g0b-ua-a"); ok || err != nil {
		t.Errorf("Exists when podman exits 1 = %v, %v; want false, nil", ok, err)
	}
}

func TestRemoteRuntimeExitCodes(t *testing.T) {
	for _, tc := range []struct {
		code            int
		exists, exitErr bool
		transport       bool
	}{{1, false, false, false}, {125, false, true, false}, {255, false, false, true}} {
		e := func(context.Context, []string, []byte) ([]byte, []byte, error) {
			return nil, []byte("boom"), &lab.ExitError{Code: tc.code, Stderr: "boom"}
		}
		rt := RemoteRuntime(e, testSSH(t), cpAddr)
		ok, err := rt.Exists(t.Context(), "dravoip-g0b-ua-a")
		_, isExit := errors.AsType[*containers.ExitError](err)
		if ok != tc.exists || isExit != tc.exitErr || errors.Is(err, lab.ErrTransport) != tc.transport || (tc.code == 1) != (err == nil) {
			t.Errorf("exit %d: Exists = %v, %v", tc.code, ok, err)
		}
	}
}

func TestUASpecG0b(t *testing.T) {
	tp := topology.G0b()
	ua, _ := tp.UA("ua-a")
	s := UASpec(tp, ua, testRunID, []string{"--null-audio"})
	run := "/var/lib/dravoip/runs/" + testRunID + "/ua-a"
	want := containers.Spec{
		Name: "dravoip-g0b-ua-a", Image: g0a.PjsuaImage, HostNetwork: true,
		Labels: map[string]string{"io.dravoip.tool": "g0run", "io.dravoip.run": testRunID},
		Tmpfs:  []string{"/run/pjsua:rw,size=256m,mode=1777"},
		Mounts: []containers.Mount{{Host: run + "/out", Container: "/out"}, {Host: run + "/in", Container: "/in", ReadOnly: true}},
		Args:   []string{"chrt", "-f", "20", "pjsua-wrapper", "/out", "--null-audio"},
	}
	if s.Name != want.Name || s.Image != want.Image || !s.HostNetwork || s.KeepID || s.Network != "" || s.IP.IsValid() ||
		!slices.Equal(s.CapAdd, []string{"SYS_NICE"}) ||
		!slices.Equal(s.Tmpfs, want.Tmpfs) || !slices.Equal(s.Mounts, want.Mounts) || !slices.Equal(s.Args, want.Args) ||
		len(s.Labels) != 2 || s.Labels["io.dravoip.run"] != testRunID || s.Labels["io.dravoip.tool"] != "g0run" {
		t.Errorf("UASpec =\n%+v\nwant\n%+v", s, want)
	}
}

var m01 = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

// prepared is a run directory as g0a.Prepare lays it out.
func prepared(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "run")
	if err := g0a.Prepare(dir, testRunID, topology.G0b(), m01, 7, "podman"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPushRunDir(t *testing.T) {
	dir := prepared(t)
	f := newFSVMs(t)
	got, err := PushRunDir(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, m01)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ host, local, remote string }{
		{"10.78.0.10", "kamailio/g0.cfg", KamailioDir + "/" + testRunID + "/g0.cfg"},
		{"10.78.0.10", "kamailio/g0-sets.cfg", KamailioDir + "/" + testRunID + "/g0-sets.cfg"},
		{"10.78.0.10", "kamailio/g0-variant.cfg", KamailioDir + "/" + testRunID + "/g0-variant.cfg"},
		{"10.78.0.21", "ua-a/in/tone.wav", RunsDir + "/" + testRunID + "/ua-a/in/tone.wav"},
		{"10.78.0.22", "ua-b/in/tone.wav", RunsDir + "/" + testRunID + "/ua-b/in/tone.wav"},
	} {
		want, err1 := os.ReadFile(filepath.Join(dir, tc.local))
		b, err2 := os.ReadFile(f.local(tc.host, tc.remote))
		if err1 != nil || err2 != nil || !bytes.Equal(b, want) {
			t.Errorf("%s:%s does not hold %s: %v, %v", tc.host, tc.remote, tc.local, err1, err2)
		}
	}
	for host, ua := range map[string]string{"10.78.0.21": "ua-a", "10.78.0.22": "ua-b"} {
		fi, err := os.Stat(f.local(host, RunsDir+"/"+testRunID+"/"+ua+"/out"))
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o777 {
			t.Errorf("%s out directory: %v, %v; want mode 0777", ua, fi, err)
		}
		// The VMs have no user 10001, and sudo -u refuses an unknown one.
		read := host + ": sudo -n -- setpriv --reuid=10001 --regid=10001 --clear-groups -- head -c 1 -- " + RunsDir + "/" + testRunID + "/" + ua + "/in/tone.wav"
		if !slices.Contains(f.log, read) {
			t.Errorf("no read of %s's input as uid 10001 in %q", ua, f.log)
		}
	}
	if len(got) != 3 || len(got["cp"]) != 3 || len(got["ua-1"]) != 1 || got["ua-1"][0].Rel != "ua-a/in/tone.wav" ||
		len(got["ua-2"]) != 1 || got["ua-2"][0].Rel != "ua-b/in/tone.wav" {
		t.Errorf("manifests %+v", got)
	}
	for _, l := range f.log {
		if strings.HasPrefix(l, "scp ") && slices.Contains(strings.Fields(l), "-r") {
			t.Errorf("a directory copy: %s", l)
		}
	}
	// The run's directories must not exist yet.
	if _, err := PushRunDir(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, m01); err == nil {
		t.Error("a second push of the same run passed")
	}
}

func TestPushUAInputs(t *testing.T) {
	dir := t.TempDir()
	if err := g0a.LayOutUAs(dir, topology.G0b(), m01, 0, g0a.DefaultTone, "podman"); err != nil {
		t.Fatal(err)
	}
	f := newFSVMs(t)
	got, err := PushUAInputs(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, m01)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got["ua-1"]) != 1 || len(got["ua-2"]) != 1 {
		t.Errorf("manifests %+v, want one file on each ua VM", got)
	}
	for _, l := range f.log {
		if strings.Contains(l, "10.78.0.10") {
			t.Errorf("PushUAInputs reached cp: %s", l)
		}
	}
}

func TestPushPullTwoCalls(t *testing.T) {
	calls := (&Item{Item: baseline.Item{CaseID: "crosstalk", Variant: "different-relay"}}).calls(m01)
	dir := prepared(t)
	if err := g0a.LayOutUAs(dir, topology.G0b(), calls[1], 0, g0a.DefaultTone, "podman"); err != nil {
		t.Fatal(err)
	}
	f := newFSVMs(t)
	pushed, err := PushRunDir(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, calls...)
	if err != nil {
		t.Fatal(err)
	}
	for ua, peer := range map[string]string{"ua-a": "ua-b", "ua-b": "ua-a", "ua-c": "ua-d", "ua-d": "ua-c"} {
		uaOutputs(t, f, ua, peer)
	}
	pulled, err := PullOutputs(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, calls...)
	if err != nil {
		t.Fatal(err)
	}
	for vm, uas := range map[string][]string{"ua-1": {"ua-a", "ua-c"}, "ua-2": {"ua-b", "ua-d"}} {
		var in, out []string
		for _, f := range pushed[vm] {
			in = append(in, f.Rel)
		}
		for _, f := range pulled[vm] {
			if ua, _, _ := strings.Cut(f.Rel, "/"); !slices.Contains(out, ua) {
				out = append(out, ua)
			}
		}
		if !slices.Equal(in, []string{uas[0] + "/in/tone.wav", uas[1] + "/in/tone.wav"}) || !slices.Equal(out, uas) || len(pulled[vm]) != 10 {
			t.Errorf("%s: pushed %q, pulled the outputs of %q (%d files); want the inputs and outputs of %q", vm, in, out, len(pulled[vm]), uas)
		}
	}
}

func TestPushRunDirLeftover(t *testing.T) {
	f := newFSVMs(t)
	if err := os.Mkdir(f.local("10.78.0.22", RunsDir+"/"+testRunID), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PushRunDir(t.Context(), f.exec, testSSH(t), lab.G0b(), prepared(t), testRunID, m01); err == nil {
		t.Error("PushRunDir used a run directory that ua-2 already had")
	}
}

// TestPushRunDirUmask077 prepares the run under the umask 077 g0run sets,
// so the play file is 0600 here; pjsua reads it as another uid there.
func TestPushRunDirUmask077(t *testing.T) {
	old := syscall.Umask(0o077)
	dir := prepared(t)
	syscall.Umask(old)
	f := newFSVMs(t)
	if _, err := PushRunDir(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, m01); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{RunsDir + "/" + testRunID + "/ua-a/in/tone.wav", KamailioDir + "/" + testRunID + "/g0.cfg"} {
		if !f.othersRead("10.78.0.21", p) && !f.othersRead("10.78.0.10", p) {
			t.Errorf("%s is not readable by others on its VM", p)
		}
	}
}

func TestPushRunDirBadRunID(t *testing.T) {
	f := newFSVMs(t)
	if _, err := PushRunDir(t.Context(), f.exec, testSSH(t), lab.G0b(), prepared(t), "../../../tmp/x", m01); err == nil || len(f.log) != 0 {
		t.Errorf("PushRunDir with a run ID that leaves the runs directory = %v after %q", err, f.log)
	}
}

func TestPushRunDirPartial(t *testing.T) {
	f := newFSVMs(t)
	f.failCopy = 2
	_, err := PushRunDir(t.Context(), f.exec, testSSH(t), lab.G0b(), prepared(t), testRunID, m01)
	left, rerr := os.ReadDir(f.local("10.78.0.10", KamailioDir))
	if err == nil || !strings.Contains(err.Error(), "scp failed") || len(left) != 0 || rerr != nil {
		t.Errorf("PushRunDir = %v, cp keeps %v in %s (%v); want the scp failure and nothing kept", err, left, KamailioDir, rerr)
	}
}

// uaOutputs writes the outputs a pjsua that took q leaves, with a
// recording of the peer's tone, into ua's out directory on its VM.
func uaOutputs(t *testing.T, f *fsVMs, ua, peer string) {
	vm, _ := lab.G0b().HostOf(ua)
	out := f.local(vm.Mgmt.String(), RunsDir+"/"+testRunID+"/"+ua+"/out")
	if err := os.MkdirAll(out, 0o777); err != nil {
		t.Fatal(err)
	}
	for n, c := range map[string]string{"exit-status": "0\n", "stdout.log": ">>> \n",
		"pjsua.log": "call state changed to CONFIRMED\nPJSUA destroyed\n"} {
		if err := os.WriteFile(filepath.Join(out, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, _ := topology.G0b().UA(peer)
	rec := filepath.Join(out, "rec.wav")
	if err := wav.Write(rec, 8000, tone.Sine(tone.Frequencies[p.Tone], g0a.ToneAmplitude, 0, 8000, 3*8000)); err != nil {
		t.Fatal(err)
	}
	// wavpoll's last read is the final size of rec.wav, after two whole
	// batches, the recording anchors.
	fi, err := os.Stat(rec)
	if err != nil {
		t.Fatal(err)
	}
	poll := fmt.Sprintf("100 110 -1\n200 210 44\n300 310 3884\n400 410 7724\n500 510 %d\n", fi.Size())
	if err := os.WriteFile(filepath.Join(out, "wavpoll.txt"), []byte(poll), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPullOutputs(t *testing.T) {
	f := newFSVMs(t)
	uaOutputs(t, f, "ua-a", "ua-b")
	uaOutputs(t, f, "ua-b", "ua-a")
	dir := prepared(t)
	got, err := PullOutputs(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, m01)
	if err != nil {
		t.Fatal(err)
	}
	for vm, ua := range map[string]string{"ua-1": "ua-a", "ua-2": "ua-b"} {
		local, err := lab.LocalManifest(filepath.Join(dir, ua, "out"))
		if err != nil || len(local) != 5 || len(got[vm]) != 5 {
			t.Fatalf("%s: local %v, %v; pulled %v", ua, local, err, got[vm])
		}
		for i := range local {
			if want := (lab.FileEntry{Rel: ua + "/out/" + local[i].Rel, Size: local[i].Size, SHA256: local[i].SHA256}); got[vm][i] != want {
				t.Errorf("%s: pulled %+v, want %+v", vm, got[vm][i], want)
			}
		}
	}
}

func TestPullOutputsCases(t *testing.T) {
	for name, change := range map[string]func(out string) error{
		"no out directory":  os.RemoveAll,
		"earlier rec.wav":   func(out string) error { return os.WriteFile(filepath.Join(out, "rec.wav"), []byte("old"), 0o644) },
		"earlier part pull": func(out string) error { return os.WriteFile(filepath.Join(out, "exit-status"), []byte("0\n"), 0o644) },
	} {
		f := newFSVMs(t)
		uaOutputs(t, f, "ua-a", "ua-b")
		uaOutputs(t, f, "ua-b", "ua-a")
		dir := prepared(t)
		if err := change(filepath.Join(dir, "ua-a", "out")); err != nil {
			t.Fatal(err)
		}
		if _, err := PullOutputs(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, m01); err == nil {
			t.Errorf("%s: PullOutputs passed", name)
		}
	}
}

func TestPullOutputsBadRunID(t *testing.T) {
	f := newFSVMs(t)
	if _, err := PullOutputs(t.Context(), f.exec, testSSH(t), lab.G0b(), prepared(t), "../../../tmp/x", m01); err == nil || len(f.log) != 0 {
		t.Errorf("PullOutputs with a run ID that leaves the runs directory = %v after %q", err, f.log)
	}
}

// TestPullOutputsAnalyze pulls with the real scp, through the local
// sftp-server, and hands the run directory to g0a.Analyze.
func TestPullOutputsAnalyze(t *testing.T) {
	f := newFSVMs(t)
	for _, p := range []string{"/usr/lib/openssh/sftp-server", "/usr/libexec/sftp-server", "/usr/lib/ssh/sftp-server"} {
		if _, err := os.Stat(p); err == nil {
			f.sftpServer = p
			break
		}
	}
	if f.sftpServer == "" {
		t.Fatal("no sftp-server; install openssh-sftp-server")
	}
	uaOutputs(t, f, "ua-a", "ua-b")
	uaOutputs(t, f, "ua-b", "ua-a")
	dir := prepared(t)
	if _, err := PullOutputs(t.Context(), f.exec, testSSH(t), lab.G0b(), dir, testRunID, m01); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ua-a", "out", "out")); err == nil {
		t.Error("scp made ua-a/out/out")
	}
	fakeSudo(t, "", 0)
	cs, err := StartCaptures(t.Context(), HostTcpdump(t.TempDir()), bridgeStats(t), lab.G0b(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	n, caps := 0, 0
	for _, c := range g0a.Analyze(dir, topology.G0b(), m01) {
		switch {
		case strings.HasPrefix(c.Name, "ua-a ") || strings.HasPrefix(c.Name, "ua-b "):
			n++
		case strings.HasPrefix(c.Name, "capture ") || c.Name == "link-stats":
			caps++
		default:
			continue
		}
		// The fake tcpdump writes no pcap to read.
		if c.Err != nil && c.Name != "capture read" && c.Name != "capture fragments" {
			t.Errorf("%s: %v", c.Name, c.Err)
		}
		if c.Name == "link-stats" && c.Detail != "bridge tx_dropped 12 before, 15 after" {
			t.Errorf("link-stats: %s", c.Detail)
		}
	}
	if n != 18 || caps != 6 {
		t.Errorf("%d UA checks and %d capture checks, want 18 and 6", n, caps)
	}
}

// podmanVM answers the podman commands RemoteRuntime sends to a ua VM;
// reply gets the podman argv after sudo -n podman.
func podmanVM(t *testing.T, reply func(args []string) (string, error)) (*containers.Runtime, *[]string) {
	var calls []string
	e := func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		args := unquote(t, argv[len(argv)-1])[4:]
		calls = append(calls, strings.Join(args, " "))
		out, err := reply(args)
		return []byte(out), nil, err
	}
	return RemoteRuntime(e, testSSH(t), netip.MustParseAddr("10.78.0.21")), &calls
}

func TestUAIsAJob(t *testing.T) {
	exit := func(code int) error { return &lab.ExitError{Code: code, Stderr: "x"} }
	for _, tc := range []struct {
		name    string
		reply   map[string]string // podman subcommand to stdout; "!N" exits N
		want    UAState
		wantErr string
	}{
		{"running", map[string]string{"exists": "", "Labels": testRunID, "State": "running"}, UARunning, ""},
		{"exited", map[string]string{"exists": "", "Labels": testRunID, "State": "exited"}, UAExited, ""},
		{"absent", map[string]string{"exists": "!1"}, UAAbsent, ""},
		{"ssh lost", map[string]string{"exists": "!255"}, UAUnknown, "ssh transport failed"},
		{"ssh lost later", map[string]string{"exists": "", "Labels": "!255"}, UAUnknown, "ssh transport failed"},
		{"created", map[string]string{"exists": "", "Labels": testRunID, "State": "created"}, UAUnknown, "created"},
		{"paused", map[string]string{"exists": "", "Labels": testRunID, "State": "paused"}, UAUnknown, "paused"},
		{"no status", map[string]string{"exists": "", "Labels": testRunID, "State": ""}, UAUnknown, "status"},
		{"ssh lost last", map[string]string{"exists": "", "Labels": testRunID, "State": "!255"}, UAUnknown, "ssh transport failed"},
		{"other run", map[string]string{"exists": "", "Labels": "20261207T080000Z-0000", "State": "running"}, UAUnknown, "20261207T080000Z-0000"},
	} {
		rt, _ := podmanVM(t, func(args []string) (string, error) {
			key := args[1]
			for _, k := range []string{"Labels", "State"} {
				if args[1] == "inspect" && strings.Contains(args[3], k) {
					key = k
				}
			}
			v := tc.reply[key]
			if n, ok := strings.CutPrefix(v, "!"); ok {
				code, _ := strconv.Atoi(n)
				return "", exit(code)
			}
			return v + "\n", nil
		})
		got, err := QueryUA(t.Context(), rt, "dravoip-g0b-ua-a", testRunID)
		if got != tc.want || (tc.wantErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: QueryUA = %q, %v; want %q and an error naming %q", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestStopUA(t *testing.T) {
	for _, tc := range []struct {
		name      string
		qFails    bool
		wantCalls []string
		wantErr   string
	}{
		{"takes q", false, []string{"exec dravoip-g0b-ua-a sh -c printf \"q\\n\" > /run/pjsua/stdin", "wait dravoip-g0b-ua-a"}, ""},
		{"ignores q", true, []string{"exec dravoip-g0b-ua-a sh -c printf \"q\\n\" > /run/pjsua/stdin",
			"stop -t 10 dravoip-g0b-ua-a", "wait dravoip-g0b-ua-a"}, "did not quit on q"},
	} {
		rt, calls := podmanVM(t, func(args []string) (string, error) {
			if args[0] == "exec" && tc.qFails {
				return "", &lab.ExitError{Code: 126, Stderr: "no fifo"}
			}
			if args[0] == "wait" {
				return "0\n", nil
			}
			return "", nil
		})
		code, err := StopUA(t.Context(), rt, "dravoip-g0b-ua-a")
		if code != 0 || (tc.wantErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: StopUA = %d, %v", tc.name, code, err)
		}
		if !slices.Equal(*calls, tc.wantCalls) {
			t.Errorf("%s: podman calls %q, want %q", tc.name, *calls, tc.wantCalls)
		}
	}
	rt, _ := podmanVM(t, func(args []string) (string, error) { return "", &lab.ExitError{Code: 255, Stderr: "lost"} })
	if _, err := StopUA(t.Context(), rt, "dravoip-g0b-ua-a"); !errors.Is(err, lab.ErrTransport) {
		t.Errorf("StopUA over a lost ssh = %v, want a transport error, not a stopped UA", err)
	}
}
