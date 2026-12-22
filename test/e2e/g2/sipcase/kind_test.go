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
// context has ended; the container exit1 exits with 1. Running ua-b
// creates the file bound, unless it is empty.
func fakeRuntime(calls *[]string, runs map[string]string, hang, exit1, bound string) *containers.Runtime {
	rt := &containers.Runtime{Name: "podman"}
	rt.Cmd = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		call := args[0] + " " + args[len(args)-1]
		switch args[0] {
		case "run":
			name := args[slices.Index(args, "--name")+1]
			call, runs[name] = "run "+name, strings.Join(args, " ")
			if name == "dravoip-sipcase-ua-b" && bound != "" {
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
		err := kind(t.Context(), fakeRuntime(&calls, runs, c.hang, c.exit1, bound), top, dir, bin, map[string]string{"ua-a": script}, time.Second)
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
		err := kind(c.ctx, fakeRuntime(&calls, map[string]string{}, "", "", ""), top, t.TempDir(), bin, nil, time.Second)
		want := []string{"run dravoip-sipcase-ua-b", "rm dravoip-sipcase-ua-b"}
		if err == nil || !strings.Contains(err.Error(), c.err) || !slices.Equal(calls, want) {
			t.Errorf("%s: got %v and podman calls %q, want an error with %q and %q", c.name, err, calls, c.err, want)
		}
	}
}

func TestUsage(t *testing.T) {
	ok := []string{"kind", "-network", "dravoip-sipcase", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-sipua", "sipua", "-out", "out"}
	q := []string{"query", "-capture", "ng.pcap", "-relay", "10.89.0.11:25001", "-claim", "claim-1", "-epoch", "e1", "-call", "c", "-out", t.TempDir()}
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"lab"}, 2},
		{append(slices.Clone(ok), "extra"), 2},
		{append(slices.Clone(ok), "-limit", "0s"), 2},
		{slices.Concat(ok[:6], []string{"x", "-sipua", "sipua", "-out", "out"}), 2},
		{slices.Concat(ok[:7], []string{"-out", "out"}), 2},
		{slices.Concat(ok[:6], []string{"10.90.0.4", "-sipua", "sipua", "-out", "out"}), 1},
		{q, 2},
		{slices.Concat(q[:4], []string{"10.89.0.11"}, q[5:], []string{"ngquery"}), 2},
		{slices.Concat(q[:6], []string{""}, q[7:], []string{"ngquery"}), 2},
	} {
		var stderr strings.Builder
		if code := run(t.Context(), c.args, &stderr); code != c.code {
			t.Errorf("%q: exit %d, %q; want %d", c.args, code, stderr.String(), c.code)
		}
	}
}
