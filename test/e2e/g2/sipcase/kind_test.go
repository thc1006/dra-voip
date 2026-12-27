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
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/containers"
)

// fakeRuntime records each podman call as its verb and container, a stop
// with its arguments, and each run's arguments in runs. Waiting for the
// container hang blocks until its context ends, as does any wait whose
// context has ended; the container exit1 exits with 1. Running the UA
// whose sip.log is bound creates that file, unless bound is empty.
func fakeRuntime(calls *[]string, runs map[string]string, hang, exit1, bound string) *containers.Runtime {
	rt := &containers.Runtime{Name: "podman"}
	rt.Cmd = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		call := args[0] + " " + args[len(args)-1]
		switch args[0] {
		case "run":
			name := args[slices.Index(args, "--name")+1]
			call, runs[name] = "run "+name, strings.Join(args, " ")
			if bound != "" && name == "dravoip-sipcase-"+filepath.Base(filepath.Dir(filepath.Dir(bound))) {
				if err := os.WriteFile(bound, nil, 0o644); err != nil {
					return nil, nil, err
				}
			}
		case "rm":
			call = "rm " + args[2]
		case "stop":
			call = strings.Join(args, " ")
		}
		*calls = append(*calls, call)
		switch {
		case call == "wait "+hang || args[0] == "wait" && ctx.Err() != nil:
			<-ctx.Done()
			return nil, nil, ctx.Err()
		case call == "wait "+exit1:
			return []byte("1\n"), nil, nil
		}
		return []byte("0\n"), nil, nil
	}
	return rt
}

// wantStopped checks that dir has the time of a stop for ua, or, if not
// stopped, none.
func wantStopped(t *testing.T, dir, ua string, stopped bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ua, "stopped"))
	if !stopped {
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s/stopped is %q (%v), want none", ua, b, err)
		}
		return
	}
	at, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b)))
	if since := time.Since(at); err != nil || perr != nil || since < 0 || since > time.Minute {
		t.Errorf("%s/stopped is %q (%v, %v), want the time of the stop", ua, b, err, perr)
	}
}

func TestKindPlacesBoth(t *testing.T) {
	top, err := g2.CallTopology("dravoip-sipcase", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	bin, script := filepath.Join(src, "sipua"), filepath.Join(src, "a.json")
	if err := os.WriteFile(bin, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	steps := `[{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22"}, {"id": "end", "file": "/triggers/bye", "timeout": "2m", "action": "bye", "code": 488}]`
	if err := os.WriteFile(script, []byte(steps), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, hang, exit1 string
		calls             []string
		err               string
	}{
		{"both exit 0", "", "", []string{"run dravoip-sipcase-ua-b", "run dravoip-sipcase-ua-a", "wait dravoip-sipcase-ua-a", "wait dravoip-sipcase-ua-b"}, ""},
		{"ua-a hangs", "dravoip-sipcase-ua-a", "", []string{"run dravoip-sipcase-ua-b", "run dravoip-sipcase-ua-a", "wait dravoip-sipcase-ua-a", "stop -t 40 dravoip-sipcase-ua-a", "wait dravoip-sipcase-ua-b"},
			"ua-a did not exit within"},
		{"ua-b exits 1", "", "dravoip-sipcase-ua-b", []string{"run dravoip-sipcase-ua-b", "run dravoip-sipcase-ua-a", "wait dravoip-sipcase-ua-a", "wait dravoip-sipcase-ua-b"}, "ua-b exited with 1"},
	} {
		var calls []string
		runs := map[string]string{}
		dir := t.TempDir()
		bound := filepath.Join(dir, "ua-b", "out", "sip.log")
		rt := fakeRuntime(&calls, runs, c.hang, c.exit1, bound)
		cmd := rt.Cmd
		rt.Cmd = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
			if args[0] == "stop" {
				wantStopped(t, dir, strings.TrimPrefix(args[len(args)-1], "dravoip-sipcase-"), true)
			}
			return cmd(ctx, args...)
		}
		err := kind(t.Context(), rt, top, dir, bin, "ua-a", "ua-b", map[string]string{"ua-a": script}, time.Second)
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.err)
		}
		if len(calls) < 2 {
			t.Fatalf("%s: podman calls %q, error %v", c.name, calls, err)
		}
		rm := calls[len(calls)-2:]
		slices.Sort(rm)
		if got := calls[:len(calls)-2]; !slices.Equal(got, c.calls) || !slices.Equal(rm, []string{"rm dravoip-sipcase-ua-a", "rm dravoip-sipcase-ua-b"}) {
			t.Errorf("%s: podman calls %q, want %q then both removed", c.name, calls, c.calls)
		}
		for _, ua := range []string{"ua-a", "ua-b"} {
			wantStopped(t, dir, ua, "dravoip-sipcase-"+ua == c.hang)
		}
		a, b := runs["dravoip-sipcase-ua-a"], runs["dravoip-sipcase-ua-b"]
		for _, want := range []string{"/in/sipua -ua ua-a -addr 10.89.0.", ":5060 -proxy 10.89.0.4:5060 -rtp 4000 -tone ", " -out /out -script /in/script.json", "/triggers:ro"} {
			if !strings.Contains(a, want) {
				t.Errorf("%s: ua-a's run %q lacks %q", c.name, a, want)
			}
		}
		if !strings.HasSuffix(b, "-out /out") {
			t.Errorf("%s: ua-b's run %q, want no script", c.name, b)
		}
		got, err := os.ReadFile(filepath.Join(dir, "ua-a", "in", "script.json"))
		st, serr := os.Stat(filepath.Join(dir, "ua-b", "in", "sipua"))
		want := `[{"action":"invite","id":"call","to":"sip:ua-b@10.89.0.222"},{"action":"bye","code":488,"file":"/triggers/bye","id":"end","timeout":"2m"}]`
		if err != nil || string(got) != want || serr != nil || st.Mode().Perm() != 0o755 {
			t.Errorf("%s: ua-a's script %s (%v), want %s; ua-b's sipua %v (%v), want mode 0755", c.name, got, err, want, st, serr)
		}
		wantTop, _ := json.Marshal(top)
		if b, err := os.ReadFile(filepath.Join(dir, "topology.json")); string(b) != string(wantTop) {
			t.Errorf("%s: topology.json %s (%v), want %s", c.name, b, err, wantTop)
		}
	}
}

// TestKindUsedOut: triggers of an earlier call stop a call before podman.
func TestKindUsedOut(t *testing.T) {
	top, err := g2.CallTopology("dravoip-sipcase", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	newTriggers(t, dir, "bye")
	var calls []string
	rt := fakeRuntime(&calls, map[string]string{}, "", "", filepath.Join(dir, "ua-b", "out", "sip.log"))
	if err := kind(t.Context(), rt, top, dir, os.DevNull, "ua-a", "ua-b", nil, time.Second); !errors.Is(err, fs.ErrExist) || len(calls) != 0 {
		t.Errorf("kind() = %v after %q, want an error that triggers exists and no podman call", err, calls)
	}
}

func TestKindPlacesPair(t *testing.T) {
	top, err := g2.CallTopology("dravoip-sipcase", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 6)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	bin, script := filepath.Join(src, "sipua"), filepath.Join(src, "e.json")
	if err := os.WriteFile(bin, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(`[{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	runs := map[string]string{}
	dir := t.TempDir()
	rt := fakeRuntime(&calls, runs, "", "", filepath.Join(dir, "ua-f", "out", "sip.log"))
	if err := kind(t.Context(), rt, top, dir, bin, "ua-e", "ua-f", map[string]string{"ua-e": script}, time.Second); err != nil {
		t.Fatal(err)
	}
	want := []string{"run dravoip-sipcase-ua-f", "run dravoip-sipcase-ua-e", "wait dravoip-sipcase-ua-e", "wait dravoip-sipcase-ua-f"}
	if got := calls[:len(calls)-2]; !slices.Equal(got, want) {
		t.Errorf("podman calls %q, want %q then both removed", calls, want)
	}
	if f := runs["dravoip-sipcase-ua-f"]; !strings.Contains(f, "--ip 10.89.0.226 --mac-address 0a:64:0a:59:00:e2 ") {
		t.Errorf("ua-f's run %q, want the MAC made from its IP", f)
	}
	if e := runs["dravoip-sipcase-ua-e"]; !strings.Contains(e, "--ip 10.89.0.225 --mac-address 0a:64:0a:59:00:e1 ") || !strings.Contains(e, "-ua ua-e -addr 10.89.0.225:5060 ") || !strings.Contains(e, "-script /in/script.json") {
		t.Errorf("ua-e's run %q, want ua-e at .225 with its script", e)
	}
	got, err := os.ReadFile(filepath.Join(dir, "ua-e", "in", "script.json"))
	if want := `[{"action":"invite","id":"call","to":"sip:ua-f@10.89.0.226"}]`; err != nil || string(got) != want {
		t.Errorf("ua-e's script %s (%v), want %s", got, err, want)
	}
	rt = fakeRuntime(&calls, runs, "", "", "")
	if err := kind(t.Context(), rt, top, t.TempDir(), bin, "ua-e", "ua-f", nil, time.Second); err == nil || !strings.Contains(err.Error(), "ua-f did not bind") {
		t.Errorf("ua-f never binds: got %v", err)
	}
}

// TestRunKindPair runs sipcase kind against a podman that only logs its
// calls, binds every UA at once and has each exit 0.
func TestRunKindPair(t *testing.T) {
	path := t.TempDir()
	calls := filepath.Join(path, "calls")
	podman := "#!/bin/sh\necho \"$*\" >>" + calls + "\nfor a; do case $a in *:/out) : >\"${a%:/out}/sip.log\";; esac; done\n" +
		"if [ \"$1\" = wait ]; then echo 0; fi\n"
	if err := os.WriteFile(filepath.Join(path, "podman"), []byte(podman), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", path)
	t.Setenv("CONTAINER_RUNTIME", "")
	src := t.TempDir()
	bin, script := filepath.Join(src, "sipua"), filepath.Join(src, "a.json")
	if err := os.WriteFile(bin, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(`[{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags          []string
		caller, callee string
	}{
		{nil, "ua-a", "ua-b"},
		{[]string{"-a-ua", "ua-g", "-b-ua", "ua-h"}, "ua-g", "ua-h"},
	} {
		if err := os.RemoveAll(calls); err != nil {
			t.Fatal(err)
		}
		out := t.TempDir()
		args := append([]string{"kind", "-network", "dravoip-sipcase", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4",
			"-sipua", bin, "-out", out, "-a", script, "-limit", "1s"}, tc.flags...)
		var stderr strings.Builder
		if code := run(t.Context(), args, io.Discard, &stderr); code != 0 {
			t.Errorf("%q: exit %d, %q; want 0", tc.flags, code, stderr.String())
			continue
		}
		b, err := os.ReadFile(calls)
		var runs []string
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) > 0 && f[0] == "run" {
				runs = append(runs, f[slices.Index(f, "--name")+1])
			}
		}
		if want := []string{"dravoip-sipcase-" + tc.callee, "dravoip-sipcase-" + tc.caller}; err != nil || !slices.Equal(runs, want) {
			t.Errorf("%q: podman runs %q (%v), want %q", tc.flags, runs, err, want)
		}
		got, err := os.ReadFile(filepath.Join(out, tc.caller, "in", "script.json"))
		_, cerr := os.Stat(filepath.Join(out, tc.callee, "in", "script.json"))
		if err != nil || !strings.Contains(string(got), `"to":"sip:`+tc.callee+`@10.89.0.`) || cerr == nil {
			t.Errorf("%q: %s's script %s (%v), want it to call %s, who has none (%v)", tc.flags, tc.caller, got, err, tc.callee, cerr)
		}
	}
}

func TestSipuaArgs(t *testing.T) {
	top, err := g2.CallTopology("dravoip-sipcase", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	ua, err := top.UA("ua-b")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/in/sipua", "-ua", "ua-b", "-addr", ua.IP.String() + ":5060", "-proxy", "10.89.0.4:5060", "-rtp", strconv.Itoa(int(ua.RTPPort)),
		"-tone", strconv.Itoa(ua.Tone), "-out", "/out"}
	if got := sipuaArgs(top, ua, false); !slices.Equal(got, want) {
		t.Errorf("without a script: %q, want %q", got, want)
	}
	want = append(want, "-script", "/in/script.json")
	if got := sipuaArgs(top, ua, true); !slices.Equal(got, want) {
		t.Errorf("with a script: %q, want %q", got, want)
	}
}

func TestKindWaitsForUAB(t *testing.T) {
	top, err := g2.CallTopology("dravoip-sipcase", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "sipua")
	if err := os.WriteFile(bin, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  string
	}{
		{"ua-b never binds", t.Context(), "ua-b did not bind"},
		{"stopped while waiting", stopped, "context canceled"},
	} {
		var calls []string
		err := kind(c.ctx, fakeRuntime(&calls, map[string]string{}, "", "", ""), top, t.TempDir(), bin, "ua-a", "ua-b", nil, time.Second)
		want := []string{"run dravoip-sipcase-ua-b", "rm dravoip-sipcase-ua-b"}
		if err == nil || !strings.Contains(err.Error(), c.err) || !slices.Equal(calls, want) {
			t.Errorf("%s: got %v and podman calls %q, want an error with %q and %q", c.name, err, calls, c.err, want)
		}
	}
}

func TestUsage(t *testing.T) {
	ok := []string{"kind", "-network", "dravoip-sipcase", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-sipua", "sipua", "-out", "out"}
	lab := []string{"lab", "-ssh", "ssh", "-out", t.TempDir(), "-sipua", "no-sipua"}
	q := []string{"query", "-capture", "ng.pcap", "-relay", "10.89.0.11:25001", "-claim", "claim-1", "-epoch", "e1", "-call", "c", "-out", t.TempDir()}
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"lab"}, 2},
		{append(slices.Clone(ok), "extra"), 2},
		{append(slices.Clone(ok), "-limit", "0s"), 2},
		{append(slices.Clone(ok), "-a-ua", "ua-b"), 2},
		{slices.Concat(ok[:6], []string{"x", "-sipua", "sipua", "-out", "out"}), 2},
		{slices.Concat(ok[:7], []string{"-out", "out"}), 2},
		{slices.Concat(ok[:6], []string{"10.90.0.4", "-sipua", "sipua", "-out", "out"}), 1},
		{lab[:5], 2},
		{append(slices.Clone(lab), "extra"), 2},
		{append(slices.Clone(lab), "-limit", "0s"), 2},
		{append(slices.Clone(lab), "-a-ua", "ua-b"), 2},
		{append(slices.Clone(lab), "-rtp", "65535"), 2},
		{append(slices.Clone(lab), "-beside"), 2},
		{append(slices.Clone(lab), "-a-ua", "ua-c", "-b-ua", "ua-d", "-rtp", "4100", "-run", "r1", "-beside", "r2", "-beside", "r3"), 1},
		{lab, 1},
		{q, 2},
		{slices.Concat(q[:4], []string{"10.89.0.11"}, q[5:], []string{"ngquery"}), 2},
		{slices.Concat(q[:6], []string{""}, q[7:], []string{"ngquery"}), 2},
		{[]string{"judge", "-oracle", "x", "ng13", "out"}, 2},
		{[]string{"judge", "-oracle", "x", "-env", "g0b", "m99", "out"}, 2},
	} {
		var stderr strings.Builder
		if code := run(t.Context(), c.args, io.Discard, &stderr); code != c.code {
			t.Errorf("%q: exit %d, %q; want %d", c.args, code, stderr.String(), c.code)
		}
	}
}
