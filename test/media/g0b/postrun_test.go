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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// stealLines are two samples of the lab host a second apart, with steal
// the given part of the second's 100 ticks.
func stealLines(steal int) string {
	return "1765108800000000000 cpu  10 0 10 70 0 0 0 0 0 0\n" +
		"1765108801000000000 cpu  " + strings.Join([]string{"20", "0", "20", itoa(int64(140 - steal)), "0", "0", "0", itoa(int64(steal)), "0", "0"}, " ") + "\n"
}

func TestPostRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		answer func(string, []string) (string, error, bool)
		steal  map[string]string
		check  func(a After) bool
	}{
		{"clean", nil, nil, nil, func(a After) bool {
			return len(a.Changed) == 0 && a.TaintAdded == 0 && len(a.BootIDChanged) == 0 && len(a.StealWindows) == 0
		}},
		{"bridge netfilter", map[string]string{"proc/sys/net/bridge/bridge-nf-call-iptables": "1",
			"proc/sys/net/bridge/bridge-nf-call-ip6tables": "0", "proc/sys/net/bridge/bridge-nf-call-arptables": "0"},
			answerTo("lsmod", "Module Size Used by\nbr_netfilter 1 0\n"), nil,
			func(a After) bool {
				return slices.Contains(a.Changed, "environment-assumption/bridge-netfilter: BrNetfilterLoaded changed")
			}},
		{"taint", map[string]string{"proc/sys/kernel/tainted": "512"}, nil, nil, func(a After) bool { return a.TaintAdded == 512 }},
		{"boot ID", nil, func(where string, argv []string) (string, error, bool) {
			return "new-boot\n", nil, where == "ua-1" && argv[len(argv)-1] == "/proc/sys/kernel/random/boot_id"
		}, nil, func(a After) bool { return slices.Equal(a.BootIDChanged, []string{"ua-1"}) }},
		{"host steal", nil, nil, map[string]string{"lab-host": stealLines(12)}, func(a After) bool { return len(a.StealWindows) == 1 }},
		{"worker steal only", nil, nil, map[string]string{"lab-host": stealLines(1), "worker-a": stealLines(12)},
			func(a After) bool { return len(a.StealWindows) == 0 && len(a.Changed) == 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := postRun(t, tc.files, tc.answer, tc.steal)
			if !tc.check(a) {
				t.Errorf("after %+v", a)
			}
		})
	}
}

func TestPostRunDriftRecheck(t *testing.T) {
	for want, answer := range map[string]func(string, []string) (string, error, bool){
		"precondition/lab-table: ":     answerTo("nft list tables", "table ip libvirt_network\n"),
		"precondition/libvirt-rules: ": answerTo("list table ip libvirt_network", "table ip libvirt_network {\n}\n"),
		"precondition/mgmt-route: ":    answerTo("route get 10.78.0.22", `[{"dev":"tailscale0"}]`),
		"precondition/ip-forward: ":    nil,
	} {
		files := map[string]string{}
		if answer == nil {
			files["proc/sys/net/ipv4/ip_forward"] = "0"
		}
		a := postRun(t, files, answer, nil)
		if !slices.ContainsFunc(a.Changed, func(c string) bool { return strings.HasPrefix(c, want) }) {
			t.Errorf("%s: changed %q", want, a.Changed)
		}
	}
}

// postRun takes a healthy lab's gates, then changes the host files and
// answers, writes steal samples and runs PostRun.
func postRun(t *testing.T, files map[string]string, answer func(string, []string) (string, error, bool), steal map[string]string) After {
	useHost(t, hostFiles())
	f := newLabFake(t)
	d := testDeps(t, f)
	rc := runSetup(t, d)
	before, err := PreRun(context.Background(), d, rc)
	if err != nil || len(before.NotStarted) > 0 {
		t.Fatalf("%q, %v", before.NotStarted, err)
	}
	h := hostFiles()
	for k, v := range files {
		h[k] = &fstest.MapFile{Data: []byte(v + "\n")}
	}
	useHost(t, h)
	f.answer = answer
	for m, s := range steal {
		if err := os.WriteFile(filepath.Join(rc.Dir, "lab", "steal-"+m+".txt"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := PostRun(context.Background(), d, rc, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"after.json", "kernel.json"} {
		if _, err := os.Stat(filepath.Join(rc.Dir, "lab/after", name)); err != nil {
			t.Error(err)
		}
	}
	return a
}

func TestPostRunReadsRunContext(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: t.TempDir()}
	if _, err := PostRun(context.Background(), d, rc, GateResult{}); err == nil || !strings.Contains(err.Error(), "no lab/before") {
		t.Errorf("a run directory without lab/before: %v", err)
	}
}
