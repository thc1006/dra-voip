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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labCalls are two calls at once.
var labCalls = []g0a.Call{
	{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second},
	{Caller: "ua-d", Callee: "ua-c", Duration: 20 * time.Second},
}

// fakeSSH returns an SSH with a key file, and an Exec that records each
// remote command as its host and command and fails on host fail.
func fakeSSH(t *testing.T, ran *[]string, fail string) (lab.SSH, lab.Exec) {
	t.Helper()
	key := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		host := argv[len(argv)-3]
		*ran = append(*ran, host+" "+argv[len(argv)-1])
		if host == fail {
			return nil, nil, errors.New("failed")
		}
		return nil, nil, nil
	}
	return lab.SSH{User: "dravoip", Key: key, KnownHosts: key}, e
}

func TestLabPush(t *testing.T) {
	var ran []string
	s, e := fakeSSH(t, &ran, "")
	dir := t.TempDir()
	bin := []byte("sipua binary")
	scripts := map[string][]byte{"ua-a": []byte(`[{"id": "a"}]`), "ua-d": []byte(`[{"id": "d"}]`)}
	push := pushUAs
	t.Cleanup(func() { pushUAs = push })
	pushUAs = func(_ context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, _, runID string, calls ...g0a.Call) (map[string]lab.Manifest, error) {
		ran = append(ran, "push "+runID)
		if !slices.Equal(calls, labCalls) {
			t.Errorf("pushed the calls %v, want %v", calls, labCalls)
		}
		for _, ua := range []string{"ua-a", "ua-b", "ua-c", "ua-d"} {
			in := filepath.Join(dir, ua, "in")
			b, err := os.ReadFile(filepath.Join(in, "sipua"))
			fi, serr := os.Stat(filepath.Join(in, "sipua"))
			if err != nil || serr != nil || !bytes.Equal(b, bin) || fi.Mode().Perm()&0o111 == 0 {
				t.Errorf("%s's sipua at the push: %q, %v, %v, want %q and executable", ua, b, err, serr, bin)
			}
			b, err = os.ReadFile(filepath.Join(in, "script.json"))
			if want, ok := scripts[ua]; ok != (err == nil) || !bytes.Equal(b, want) {
				t.Errorf("%s's script.json at the push: %q, %v, want %q", ua, b, err, want)
			}
			if _, err := os.Stat(filepath.Join(in, "tone.wav")); err != nil {
				t.Errorf("%s has no play file at the push: %v", ua, err)
			}
		}
		return nil, nil
	}
	if err := labPush(t.Context(), e, s, lab.G0b(), topology.G0b(), dir, "r1", labCalls, bin, scripts); err != nil {
		t.Fatalf("labPush() = %v", err)
	}
	want := []string{"push r1", "dravoip@10.78.0.21 'mkdir' '--' '/var/lib/dravoip/runs/r1/triggers'",
		"dravoip@10.78.0.22 'mkdir' '--' '/var/lib/dravoip/runs/r1/triggers'"}
	if !slices.Equal(ran, want) {
		t.Errorf("labPush() ran %q, want %q", ran, want)
	}
}

func TestLabPushFails(t *testing.T) {
	for _, tc := range []struct {
		name, push, ssh string // the step that fails
		want            []string
		err             string
	}{
		{name: "push", push: "failed", want: []string{"push"}, err: "failed"},
		{name: "ua-2", ssh: "dravoip@10.78.0.22", want: []string{"push", "dravoip@10.78.0.21", "dravoip@10.78.0.22"}, err: "on ua-2: failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ran []string
			s, e := fakeSSH(t, &ran, tc.ssh)
			push := pushUAs
			t.Cleanup(func() { pushUAs = push })
			pushUAs = func(context.Context, lab.Exec, lab.SSH, lab.Lab, string, string, ...g0a.Call) (map[string]lab.Manifest, error) {
				ran = append(ran, "push")
				if tc.push != "" {
					return nil, errors.New(tc.push)
				}
				return nil, nil
			}
			err := labPush(t.Context(), e, s, lab.G0b(), topology.G0b(), t.TempDir(), "r1", labCalls, nil, nil)
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("labPush() = %v, want %q", err, tc.err)
			}
			for i, r := range ran {
				ran[i], _, _ = strings.Cut(r, " ")
			}
			if !slices.Equal(ran, tc.want) {
				t.Errorf("labPush() ran %q, want %q", ran, tc.want)
			}
		})
	}
}

func TestLabSpec(t *testing.T) {
	top := topology.G0b()
	ua, err := top.UA("ua-b")
	if err != nil {
		t.Fatal(err)
	}
	s := labSpec(top, ua, "r1", true, false)
	want := []string{"chrt", "-f", "20", "/in/sipua", "-ua", "ua-b", "-addr", "10.77.0.22:5060", "-proxy", "10.77.0.10:5060",
		"-rtp", "4000", "-tone", strconv.Itoa(ua.Tone), "-out", "/out", "-script", "/in/script.json"}
	if !slices.Equal(s.Args, want) {
		t.Errorf("Args = %q, want %q", s.Args, want)
	}
	want = append(want[:len(want)-2], "-calls", "/in/script.json")
	if got := labSpec(top, ua, "r1", true, true).Args; !slices.Equal(got, want) {
		t.Errorf("Args for many calls = %q, want %q", got, want)
	}
	if env := map[string]string{"GOMAXPROCS": "1"}; !maps.Equal(s.Env, env) {
		t.Errorf("Env = %v, want %v", s.Env, env)
	}
	mounts := []containers.Mount{
		{Host: "/var/lib/dravoip/runs/r1/ua-b/out", Container: "/out"},
		{Host: "/var/lib/dravoip/runs/r1/ua-b/in", Container: "/in", ReadOnly: true},
		{Host: "/var/lib/dravoip/runs/r1/triggers", Container: "/triggers", ReadOnly: true},
	}
	if !slices.Equal(s.Mounts, mounts) {
		t.Errorf("Mounts = %+v, want %+v", s.Mounts, mounts)
	}
	if s.Name != "dravoip-g0b-ua-b" || !s.HostNetwork || !slices.Equal(s.CapAdd, []string{"SYS_NICE"}) {
		t.Errorf("Name, HostNetwork, CapAdd = %q, %v, %q; want dravoip-g0b-ua-b, true, [SYS_NICE]", s.Name, s.HostNetwork, s.CapAdd)
	}
}

var testLogin = labLogin{netip.MustParseAddr("10.77.0.200"), "voip.test", "zq-secret", "1004"}

// With a registrar both UAs log in there and the caller calls the number;
// the password is only in the container's secrets.
func TestLabLogin(t *testing.T) {
	o := labOptions{caller: "ua-c", callee: "ua-d", login: testLogin}
	top, called, err := o.topology()
	if err != nil || called != "sip:1004@voip.test" {
		t.Fatalf("calls %q, %v; want sip:1004@voip.test", called, err)
	}
	if b, err := json.Marshal(top); err != nil || strings.Contains(string(b), "zq-secret") {
		t.Errorf("the topology %s, %v; want no password", b, err)
	}
	for _, name := range []string{"ua-c", "ua-d"} {
		ua, err := top.UA(name)
		if err != nil {
			t.Fatal(err)
		}
		s := labSpec(top, ua, "r1", false, false)
		args := strings.Join(s.Args, " ")
		if !strings.Contains(args, " -proxy 10.77.0.200:5060 ") || !strings.HasSuffix(args, " -out /out -realm voip.test --password=***") || s.Secrets["--password=***"] != "--password=zq-secret" {
			t.Errorf("%s runs %q with secrets %v, want its login at the registrar", name, args, s.Secrets)
		}
	}
}

// ua-e to ua-j call each other on ports of their own, beside G0b's UAs,
// whose calls keep G0b's topology.
func TestLabMoreUAs(t *testing.T) {
	for _, tc := range []struct{ caller, callee, called, args string }{
		{"ua-g", "ua-h", "sip:ua-h@10.77.0.24:5070", " -addr 10.77.0.23:5070 -proxy 10.77.0.10:5060 -rtp 4010 "},
		{"ua-i", "ua-j", "sip:ua-j@10.77.0.22:5080", " -addr 10.77.0.21:5080 -proxy 10.77.0.10:5060 -rtp 4020 "},
	} {
		top, called, err := labOptions{caller: tc.caller, callee: tc.callee}.topology()
		if err != nil || called != tc.called {
			t.Fatalf("%s calls %q, %v; want %s", tc.caller, called, err, tc.called)
		}
		ua, err := top.UA(tc.caller)
		if err != nil {
			t.Fatal(err)
		}
		s := labSpec(top, ua, "r1", false, false)
		if args := strings.Join(s.Args, " "); s.Name != "dravoip-g0b-"+tc.caller || !strings.Contains(args, tc.args) {
			t.Errorf("%s runs %q, want %q", s.Name, args, tc.args)
		}
	}
	if top, called, err := (labOptions{caller: "ua-a", callee: "ua-b"}).topology(); err != nil || called != "sip:ua-b@10.77.0.22" || len(top.UAs) != 4 {
		t.Errorf("ua-a calls %q among %d UAs, %v; want sip:ua-b@10.77.0.22 among 4", called, len(top.UAs), err)
	}
}

// With -kamailio both UAs send to Kamailio there.
func TestLabKamailio(t *testing.T) {
	o := labOptions{caller: "ua-c", callee: "ua-d", kamailio: netip.MustParseAddr("10.77.0.11")}
	top, _, err := o.topology()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{o.caller, o.callee} {
		ua, err := top.UA(name)
		if err != nil {
			t.Fatal(err)
		}
		if args := strings.Join(labSpec(top, ua, "r1", false, false).Args, " "); !strings.Contains(args, " -proxy 10.77.0.11:5060 ") {
			t.Errorf("%s runs %q, want the proxy 10.77.0.11:5060", name, args)
		}
	}
}

func TestLabUsage(t *testing.T) {
	login := []string{"-ssh", "/s", "-sipua", "/sipua", "-out", t.TempDir(), "-registrar", "10.77.0.200", "-realm", "voip.test", "-password", "zq-secret", "-number", "1004"}
	for _, k := range []string{"-registrar", "-realm", "-password", "-number"} {
		i := slices.Index(login, k)
		if code := labMain(t.Context(), slices.Delete(slices.Clone(login), i, i+2), io.Discard); code != 2 {
			t.Errorf("lab without %s: exit status %d, want 2", k, code)
		}
	}
	if code := labMain(t.Context(), append(slices.Clone(login), "-calls", "/calls.json"), io.Discard); code != 2 {
		t.Errorf("lab with many calls through a registrar: exit status %d, want 2", code)
	}
	if code := labMain(t.Context(), append(slices.Clone(login), "-kamailio", "10.77.0.11"), io.Discard); code != 2 {
		t.Errorf("lab with a registrar and Kamailio's address: exit status %d, want 2", code)
	}
	if code := labMain(t.Context(), append(slices.Clone(login[:6]), "-kamailio", "x"), io.Discard); code != 2 {
		t.Errorf("lab with Kamailio's address x: exit status %d, want 2", code)
	}
}

// labFake plays podman and the UAs' sip.log on the UA VMs of lab.G0b().
// It records each call as the VM and podman's verb and UA, or "bound"
// and the UA for a read of its sip.log, and "registered" for one of the
// file of that name; not podman container's, and none whose context has
// ended.
type labFake struct {
	ran  []string
	runs map[string]string // a UA's podman run arguments

	left, noPs      string // the VMs with a container of a lab run, and whose podman ps fails
	taken, down     string // the UAs whose name another run's container has, and whose podman's ssh fails
	dropped         string // the verb and UA of the call whose ssh is lost
	unbound, exited string // the UAs that never write sip.log, and that exit without
	early           string // the UA that exits soon after it wrote sip.log
	lost            string // the UA whose sip.log cannot be read
	exit1, hang     string // the UAs that exit with 1, and that never exit

	cut    string // the verb and UA of the call that cancel comes in
	cancel context.CancelFunc
}

func (f *labFake) exec(ctx context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
	vm := map[string]string{"dravoip@10.78.0.21": "ua-1", "dravoip@10.78.0.22": "ua-2"}[argv[len(argv)-3]]
	w := strings.Split(strings.Trim(argv[len(argv)-1], "'"), "' '")[4:]
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if out, file, ok := strings.Cut(w[0], "/out/"); ok && (file == "sip.log" || file == "registered") {
		ua := path.Base(out)
		f.ran = append(f.ran, vm+" "+strings.Replace(file, "sip.log", "bound", 1)+" "+ua)
		switch ua {
		case f.unbound, f.exited:
			return nil, nil, &lab.ExitError{Code: 3}
		case f.lost:
			return nil, nil, &lab.ExitError{Code: 255}
		}
		return nil, nil, nil
	}
	args := strings.Join(w, " ")
	if w[0] == "ps" || w[0] == "network" {
		f.ran = append(f.ran, vm+" "+w[0])
		switch {
		case w[0] == "ps" && vm == f.noPs:
			return nil, nil, &lab.ExitError{Code: 255}
		case vm == f.left && strings.HasPrefix(args, "ps -a --filter label=io.dravoip.tool=g0run "):
			return []byte("dravoip-g0b-left\n"), nil, nil
		}
		return nil, nil, nil
	}
	ua := strings.TrimPrefix(w[len(w)-1], "dravoip-g0b-")
	if w[0] == "run" {
		ua = strings.TrimPrefix(w[slices.Index(w, "--name")+1], "dravoip-g0b-")
		f.runs[ua] = args
	}
	if w[0] != "container" {
		f.ran = append(f.ran, vm+" "+w[0]+" "+ua)
	}
	switch {
	case ua == f.down:
		return nil, nil, &lab.ExitError{Code: 255}
	case w[0]+" "+ua == f.dropped:
		return nil, nil, &lab.ExitError{Code: 255}
	case w[0]+" "+ua == f.cut:
		f.cancel()
		return nil, nil, ctx.Err()
	case w[0] == "run" && ua == f.taken:
		return nil, nil, &lab.ExitError{Code: 125, Stderr: "the container name is already in use"}
	case strings.HasPrefix(args, "container inspect") && strings.Contains(args, `"io.dravoip.run"`):
		switch ua {
		case f.taken:
			return []byte("r0\n"), nil, nil
		case "left":
			return []byte("r2\n"), nil, nil
		}
		_, label, _ := strings.Cut(f.runs[ua], "io.dravoip.run=")
		id, _, _ := strings.Cut(label, " ")
		return []byte(id + "\n"), nil, nil
	case strings.HasPrefix(args, "container inspect"):
		if ua == f.exited || ua == f.early {
			return []byte("exited\n"), nil, nil
		}
		return []byte("running\n"), nil, nil
	case w[0] == "wait" && ua == f.hang:
		<-ctx.Done()
		return nil, nil, ctx.Err()
	case w[0] == "wait" && ua == f.exit1:
		return []byte("1\n"), nil, nil
	}
	return []byte("0\n"), nil, nil
}

func TestLabRun(t *testing.T) {
	start := []string{"ua-2 ps", "ua-2 network", "ua-1 ps", "ua-1 network",
		"ua-2 run ua-b", "ua-1 run ua-c", "ua-2 bound ua-b", "ua-1 run ua-a", "ua-1 bound ua-c", "ua-2 run ua-d"}
	waits := []string{"ua-2 wait ua-d", "ua-1 wait ua-a", "ua-1 wait ua-c", "ua-2 wait ua-b"}
	end := []string{"pull", "ua-2 rm ua-b", "ua-1 rm ua-c", "ua-1 rm ua-a", "ua-2 rm ua-d"}
	for _, tc := range []struct {
		name   string
		f      labFake
		beside []string
		want   []string
		err    string
		login  bool
	}{
		{name: "ok", want: slices.Concat(start, waits, end)},
		{name: "caller fails", f: labFake{exit1: "ua-a"}, want: slices.Concat(start, waits, end), err: "dravoip-g0b-ua-a exited with 1"},
		{name: "past the limit", f: labFake{hang: "ua-d"}, want: slices.Concat(start, waits[:1], []string{"ua-2 stop ua-d"}, waits[1:], end),
			err: "dravoip-g0b-ua-d did not exit within"},
		{name: "callee not bound", f: labFake{unbound: "ua-c"}, want: slices.Concat(start[:9], []string{"ua-1 stop ua-a", "ua-1 stop ua-c", "ua-2 stop ua-b"}, end[:4]),
			err: "ua-c had not bound its SIP socket"},
		{name: "callee exits unbound", f: labFake{exited: "ua-c"}, want: slices.Concat(start[:9], []string{"ua-1 stop ua-a", "ua-1 stop ua-c", "ua-2 stop ua-b"}, end[:4]),
			err: "ua-c exited before it bound its SIP socket"},
		{name: "callee exits early", f: labFake{early: "ua-c"}, want: slices.Concat(start, waits, end)},
		{name: "read fails", f: labFake{lost: "ua-b"}, want: slices.Concat(start[:7], []string{"ua-1 stop ua-c", "ua-2 stop ua-b"}, end[:3]),
			err: "waiting for ua-b's sip.log"},
		{name: "registrar", login: true, want: slices.Concat(start[:6], []string{"ua-2 registered ua-b", "ua-1 run ua-a", "ua-1 registered ua-c", "ua-2 run ua-d"}, waits, end)},
		{name: "callee not registered", login: true, f: labFake{unbound: "ua-b"}, want: slices.Concat(start[:6], []string{"ua-2 registered ua-b", "ua-1 stop ua-c", "ua-2 stop ua-b"}, end[:3]),
			err: "ua-b had not registered"},
		{name: "leftover", f: labFake{left: "ua-1"}, want: start[:4], err: "cannot start on ua-1"},
		{name: "beside a run", f: labFake{left: "ua-1"}, beside: []string{"r2", "r3"}, want: slices.Concat(start, waits, end)},
		{name: "beside a run, another left", f: labFake{left: "ua-1"}, beside: []string{"r3"}, want: start[:4], err: `it has the containers ["dravoip-g0b-left"]`},
		{name: "beside a run not read", f: labFake{left: "ua-1", down: "left"}, beside: []string{"r2"}, want: start[:4], err: "cannot start on ua-1"},
		{name: "ps fails", f: labFake{noPs: "ua-1"}, want: start[:3], err: "cannot start on ua-1"},
		{name: "name taken", f: labFake{taken: "ua-c"}, want: slices.Concat(start[:6], []string{"ua-2 stop ua-b"}, end[:2]), err: `ua-c is of run "r0", not r1`},
		{name: "VM lost at a start", f: labFake{down: "ua-c"}, want: slices.Concat(start[:6], []string{"ua-2 stop ua-b"}, end[:2]), err: "container inspect"},
		{name: "ssh lost in a start", f: labFake{dropped: "run ua-c"}, want: slices.Concat(start[:6], []string{"ua-1 stop ua-c", "ua-2 stop ua-b"}, end[:3]), err: "ssh to 10.78.0.21"},
		{name: "ssh lost in a wait", f: labFake{dropped: "wait ua-d"}, want: slices.Concat(start, waits[:1], []string{"ua-2 stop ua-d"}, waits[1:], end), err: "ssh to 10.78.0.22"},
		{name: "canceled at a start", f: labFake{cut: "run ua-b"}, want: slices.Concat(start[:5], []string{"ua-2 stop ua-b"}, end[:2]), err: "context canceled"},
		{name: "canceled at a wait", f: labFake{cut: "wait ua-d"},
			want: slices.Concat(start, waits[:1], []string{"ua-2 stop ua-d", "ua-1 stop ua-a", "ua-1 stop ua-c", "ua-2 stop ua-b"}, end), err: "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := fakeSSH(t, new([]string), "")
			f := &tc.f
			f.runs = map[string]string{}
			dir := t.TempDir()
			for _, ua := range []string{"ua-a", "ua-b", "ua-c", "ua-d"} {
				if err := os.Mkdir(filepath.Join(dir, ua), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			exec := func(ctx context.Context, argv []string, in []byte) ([]byte, []byte, error) {
				n := len(f.ran)
				defer func() {
					for _, call := range f.ran[n:] {
						if _, ua, ok := strings.Cut(call, " stop "); ok {
							wantStopped(t, dir, ua, true)
						}
					}
				}()
				return f.exec(ctx, argv, in)
			}
			pull := pullOutputs
			t.Cleanup(func() { pullOutputs = pull })
			pullOutputs = func(ctx context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, d, runID string, calls ...g0a.Call) (map[string]lab.Manifest, error) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				f.ran = append(f.ran, "pull")
				if d != dir || runID != "r1" || !slices.Equal(calls, labCalls) {
					t.Errorf("pulled %s, %s, %v; want %s, r1, %v", d, runID, calls, dir, labCalls)
				}
				return nil, nil
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.cancel = cancel
			o := labOptions{caller: "ua-a", callee: "ua-b"}
			if tc.login {
				o.login = testLogin
			}
			top, _, err := o.topology()
			if err != nil {
				t.Fatal(err)
			}
			err = labRun(ctx, exec, s, lab.G0b(), top, dir, "r1", labCalls, []string{"ua-a", "ua-d"}, false, tc.beside, 100*time.Millisecond)
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("labRun() = %v, want %q", err, tc.err)
			}
			if err != nil && strings.Contains(err.Error(), "did not exit within") != (f.hang != "") {
				t.Errorf("labRun() = %v, want the limit named only when a UA passed it", err)
			}
			if n := strings.Count(strings.Join(f.ran, "\n"), "bound "+f.exited); f.exited != "" && n != 1 {
				t.Errorf("read %s's sip.log %d times, want once, as it had exited", f.exited, n)
			}
			// labBound reads sip.log as often as the time allows.
			if got := slices.Compact(f.ran); !slices.Equal(got, tc.want) {
				t.Errorf("labRun() ran\n%q\nwant\n%q", got, tc.want)
			}
			for _, ua := range []string{"ua-a", "ua-b", "ua-c", "ua-d"} {
				wantStopped(t, dir, ua, strings.Contains(strings.Join(tc.want, "\n")+"\n", " stop "+ua+"\n"))
			}
			if a, b := f.runs["ua-a"], f.runs["ua-b"]; a != "" && !strings.Contains(a, " -script /in/script.json") || strings.Contains(b, "-script") {
				t.Errorf("ua-a ran %q and ua-b %q, want a script only for ua-a", a, b)
			}
		})
	}
}

// TestLabCall places a call that ends on a trigger: ua-a's wait ends once
// the bye's trigger, which the test creates when it sees ua-a's steps, is
// on ua-1.
func TestLabCall(t *testing.T) {
	s, _ := fakeSSH(t, new([]string), "")
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	bin, script := filepath.Join(dir, "sipua"), filepath.Join(dir, "a.json")
	for p, b := range map[string]string{bin: "sipua binary", script: `[{"id": "call", "action": "invite", "to": "sip:x@y"}, {"id": "bye", "action": "bye", "file": "m13-bye"}]`} {
		if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	push, pull := pushUAs, pullOutputs
	t.Cleanup(func() { pushUAs, pullOutputs = push, pull })
	var pushed []string // each UA's script
	pushUAs = func(_ context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, d, _ string, calls ...g0a.Call) (map[string]lab.Manifest, error) {
		for _, ua := range []string{calls[0].Caller, calls[0].Callee} {
			b, _ := os.ReadFile(filepath.Join(d, ua, "in", "script.json"))
			pushed = append(pushed, ua+" "+string(b))
		}
		return nil, nil
	}
	pullOutputs = func(context.Context, lab.Exec, lab.SSH, lab.Lab, string, string, ...g0a.Call) (map[string]lab.Manifest, error) {
		return nil, nil
	}
	f := &labFake{runs: map[string]string{}}
	bye := make(chan struct{})
	e := func(ctx context.Context, argv []string, in []byte) ([]byte, []byte, error) {
		host, c := argv[len(argv)-3], argv[len(argv)-1]
		switch {
		case strings.HasPrefix(c, "'mkdir'"):
			return nil, nil, nil
		case strings.HasPrefix(c, "'touch'"):
			if host == "dravoip@10.78.0.21" && strings.HasSuffix(c, "/triggers/m13-bye'") {
				close(bye)
			}
			return nil, nil, nil
		case strings.Contains(c, "/ua-a/out/steps.jsonl"):
			// The driver's part: once ua-a's steps are in live, it creates the trigger.
			if _, err := os.Stat(filepath.Join(out, "live", "ua-a", "steps.jsonl")); err == nil {
				if err := os.WriteFile(filepath.Join(out, "triggers", "m13-bye"), nil, 0o644); err != nil {
					t.Error(err)
				}
			}
			return []byte(`{"id": "call"}`), nil, nil
		case strings.Contains(c, "/ua-b/out/steps.jsonl"):
			return nil, nil, &lab.ExitError{Code: 3}
		case strings.Contains(c, "'wait' 'dravoip-g0b-ua-a'"):
			select {
			case <-bye:
			case <-ctx.Done():
			}
		}
		return f.exec(ctx, argv, in)
	}
	if err := labCall(t.Context(), e, s, out, bin, labOptions{caller: "ua-a", callee: "ua-b", scripts: map[string]string{"ua-a": script}, runID: "r1", limit: time.Minute}, io.Discard); err != nil {
		t.Fatalf("labCall() = %v", err)
	}
	want := []string{`ua-a [{"action":"invite","id":"call","to":"sip:ua-b@10.77.0.22"},{"action":"bye","file":"m13-bye","id":"bye"}]`, "ua-b "}
	if !slices.Equal(pushed, want) {
		t.Errorf("pushed the scripts %q, want %q", pushed, want)
	}
	if a, b := f.runs["ua-a"], f.runs["ua-b"]; !strings.HasSuffix(a, " -script /in/script.json") || b == "" || strings.Contains(b, "-script") {
		t.Errorf("ua-a ran %q and ua-b %q, want both, with a script only for ua-a", a, b)
	}
	var top topology.Topology
	b, err := os.ReadFile(filepath.Join(out, "topology.json"))
	if err == nil {
		err = json.Unmarshal(b, &top)
	}
	if err != nil || top.Network != "dravoip-g0b" || len(top.Relays) != 0 || len(top.Sets) != 0 {
		t.Errorf("topology.json = %s, %v; want G0b's with no relays and no sets", b, err)
	}
	b, err = os.ReadFile(filepath.Join(out, g0a.RunIDFile))
	if id := strings.TrimSpace(string(b)); err != nil || id == "" || !strings.Contains(f.runs["ua-a"], "io.dravoip.run="+id) {
		t.Errorf("%s = %q, %v; want the run of ua-a's container, %s", g0a.RunIDFile, b, err, f.runs["ua-a"])
	}
}

// TestLabCallUsedOut: triggers of an earlier call stop a call before it
// runs a command.
func TestLabCallUsedOut(t *testing.T) {
	var ran []string
	s, e := fakeSSH(t, &ran, "")
	dir := t.TempDir()
	newTriggers(t, dir, "m13-bye")
	if err := labCall(t.Context(), e, s, dir, os.DevNull, labOptions{caller: "ua-a", callee: "ua-b", runID: "r1", limit: time.Minute}, io.Discard); !errors.Is(err, fs.ErrExist) || len(ran) != 0 {
		t.Errorf("labCall() = %v and ran %q, want an error that triggers exists and nothing run", err, ran)
	}
}

// TestLabCallBeside places a call of the other two UAs on another RTP port
// beside run r2.
func TestLabCallBeside(t *testing.T) {
	s, _ := fakeSSH(t, new([]string), "")
	push, pull := pushUAs, pullOutputs
	t.Cleanup(func() { pushUAs, pullOutputs = push, pull })
	pushUAs = func(context.Context, lab.Exec, lab.SSH, lab.Lab, string, string, ...g0a.Call) (map[string]lab.Manifest, error) {
		return nil, nil
	}
	pullOutputs = pushUAs
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "sipua")
	if err := os.WriteFile(bin, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f := &labFake{runs: map[string]string{}, left: "ua-1"}
	e := func(ctx context.Context, argv []string, in []byte) ([]byte, []byte, error) {
		switch c := argv[len(argv)-1]; {
		case strings.HasPrefix(c, "'mkdir'"):
			return nil, nil, nil
		case strings.Contains(c, "/out/steps.jsonl"):
			return nil, nil, &lab.ExitError{Code: 3}
		}
		return f.exec(ctx, argv, in)
	}
	o := labOptions{caller: "ua-c", callee: "ua-d", rtp: 4100, runID: "r1", beside: []string{"r2"}, limit: time.Minute}
	if err := labCall(t.Context(), e, s, dir, bin, o, io.Discard); err != nil {
		t.Fatalf("labCall() = %v", err)
	}
	for ua, addr := range map[string]string{"ua-c": "10.77.0.23:5060", "ua-d": "10.77.0.24:5060"} {
		if want := "-ua " + ua + " -addr " + addr + " -proxy 10.77.0.10:5060 -rtp 4100 "; !strings.Contains(f.runs[ua], want) || !strings.Contains(f.runs[ua], "/runs/r1/"+ua+"/out") {
			t.Errorf("%s ran %q, want %q in run r1", ua, f.runs[ua], want)
		}
	}
	if len(f.runs) != 2 {
		t.Errorf("labCall() ran the UAs of %q, want ua-c and ua-d", f.runs)
	}
	var top topology.Topology
	b, err := os.ReadFile(filepath.Join(dir, "topology.json"))
	if err == nil {
		err = json.Unmarshal(b, &top)
	}
	c, cerr := top.UA("ua-c")
	u, uerr := top.UA("ua-a")
	if err := errors.Join(err, cerr, uerr); err != nil || c.RTPPort != 4100 || u.RTPPort != 4000 {
		t.Errorf("topology.json: %v, ua-c on port %d and ua-a on %d; want 4100 and 4000", err, c.RTPPort, u.RTPPort)
	}
}

// TestLabManyCalls places many calls between two UAs: the callee, which
// answers until it is stopped, is stopped once the caller has exited, and
// each call gets its files to itself.
func TestLabManyCalls(t *testing.T) {
	s, _ := fakeSSH(t, new([]string), "")
	push, pull := pushUAs, pullOutputs
	t.Cleanup(func() { pushUAs, pullOutputs = push, pull })
	pushed := map[string]string{}
	pushUAs = func(_ context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, d, _ string, _ ...g0a.Call) (map[string]lab.Manifest, error) {
		for _, ua := range []string{"ua-a", "ua-b"} {
			b, _ := os.ReadFile(filepath.Join(d, ua, "in", "script.json"))
			pushed[ua] = string(b)
		}
		return nil, nil
	}
	pullOutputs = func(_ context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, d, _ string, _ ...g0a.Call) (map[string]lab.Manifest, error) {
		for _, f := range []string{"ua-a/out/new-1/sip.log", "ua-a/out/new-2/sip.log", "ua-b/out/new-2/sip.log", "ua-b/out/sip.log"} {
			if err := errors.Join(os.MkdirAll(filepath.Join(d, filepath.Dir(f)), 0o755), os.WriteFile(filepath.Join(d, f), []byte(f), 0o644)); err != nil {
				t.Error(err)
			}
		}
		return nil, nil
	}
	dir, in := t.TempDir(), t.TempDir()
	bin, calls := filepath.Join(in, "sipua"), filepath.Join(in, "calls.json")
	const script = `[{"action":"invite","id":"call","to":%q}]`
	if err := errors.Join(os.WriteFile(bin, nil, 0o644),
		os.WriteFile(calls, fmt.Appendf(nil, `{"new-1":`+script+`,"new-2":`+script+`}`, "sip:x@y", "sip:x@y"), 0o644)); err != nil {
		t.Fatal(err)
	}
	f := &labFake{runs: map[string]string{}}
	e := func(ctx context.Context, argv []string, in []byte) ([]byte, []byte, error) {
		switch c := argv[len(argv)-1]; {
		case strings.HasPrefix(c, "'mkdir'"):
			return nil, nil, nil
		case strings.Contains(c, "/out/steps.jsonl"):
			return nil, nil, &lab.ExitError{Code: 3}
		}
		return f.exec(ctx, argv, in)
	}
	o := labOptions{caller: "ua-a", callee: "ua-b", calls: calls, runID: "r1", limit: time.Minute}
	if err := labCall(t.Context(), e, s, dir, bin, o, io.Discard); err != nil {
		t.Fatalf("labCall() = %v", err)
	}
	const to = "sip:ua-b@10.77.0.22"
	if want := fmt.Sprintf(`{"new-1":`+script+`,"new-2":`+script+`}`, to, to); pushed["ua-a"] != want || pushed["ua-b"] != "{}" {
		t.Errorf("pushed the scripts %q, want ua-a's %s and ua-b's {}", pushed, want)
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		if !strings.HasSuffix(f.runs[ua], " -out /out -calls /in/script.json") {
			t.Errorf("%s ran %q, want it with many calls", ua, f.runs[ua])
		}
	}
	ran := f.ran[slices.Index(f.ran, "ua-1 wait ua-a"):]
	if want := []string{"ua-1 wait ua-a", "ua-2 stop ua-b", "ua-2 wait ua-b"}; !slices.Equal(ran[:3], want) {
		t.Errorf("after the start labCall() ran %q, want first %q", ran, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "ua-b", "stopped")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ua-b/stopped is there (%v), as for a UA that did not end", err)
	}
	for f, want := range map[string]string{"calls/new-1/ua-a/out/sip.log": "ua-a/out/new-1/sip.log", "calls/new-2/ua-a/out/sip.log": "ua-a/out/new-2/sip.log",
		"calls/new-2/ua-b/out/sip.log": "ua-b/out/new-2/sip.log", "ua-b/out/sip.log": "ua-b/out/sip.log"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(b) != want {
			t.Errorf("%s has %q, %v; want what was pulled as %s", f, b, err, want)
		}
	}
}

// TestLabCallTriggerFails: the trigger that did not reach ua-1 is in a
// failed call's error, and on stderr when the call passes.
func TestLabCallTriggerFails(t *testing.T) {
	for _, exit1 := range []string{"ua-a", ""} {
		t.Run("exit1="+exit1, func(t *testing.T) { testTriggerFails(t, exit1) })
	}
}

func testTriggerFails(t *testing.T, exit1 string) {
	s, _ := fakeSSH(t, new([]string), "")
	dir := t.TempDir()
	push, pull := pushUAs, pullOutputs
	t.Cleanup(func() { pushUAs, pullOutputs = push, pull })
	pushUAs = func(context.Context, lab.Exec, lab.SSH, lab.Lab, string, string, ...g0a.Call) (map[string]lab.Manifest, error) {
		newTriggers(t, dir, "m13-bye")
		return nil, nil
	}
	pullOutputs = pushUAs
	f := &labFake{runs: map[string]string{}, exit1: exit1}
	touches, again := 0, make(chan struct{})
	e := func(ctx context.Context, argv []string, in []byte) ([]byte, []byte, error) {
		switch c := argv[len(argv)-1]; {
		case strings.HasPrefix(c, "'mkdir'"):
			return nil, nil, nil
		case strings.HasPrefix(c, "'touch'"):
			if touches++; touches == 2 {
				close(again)
			}
			return nil, nil, &lab.ExitError{Code: 255}
		case strings.Contains(c, "/out/steps.jsonl"):
			return nil, nil, &lab.ExitError{Code: 3}
		case strings.Contains(c, "'wait' 'dravoip-g0b-ua-a'"):
			select {
			case <-again:
			case <-ctx.Done():
			}
		}
		return f.exec(ctx, argv, in)
	}
	bin := filepath.Join(t.TempDir(), "sipua")
	if err := os.WriteFile(bin, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	err := labCall(t.Context(), e, s, dir, bin, labOptions{caller: "ua-a", callee: "ua-b", runID: "r1", limit: time.Minute}, &stderr)
	const lost = "trigger m13-bye on ua-1"
	if exit1 == "" {
		if err != nil || !strings.Contains(stderr.String(), lost) {
			t.Errorf("labCall() = %v, stderr %q; want no error and %q on stderr", err, stderr.String(), lost)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "ua-a exited with 1") || !strings.Contains(err.Error(), lost) {
		t.Errorf("labCall() = %v, want ua-a's exit and %q", err, lost)
	}
}
