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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// runSetup gives d a current build with the healthy rules and returns a
// run context for the M01 call.
func runSetup(t *testing.T, d Deps) RunContext {
	newBuild(t, d, true)
	host := buildFile(d, "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, lab.LibvirtRulesFile), []byte(lab.LibvirtLabRules(libvirtTable, d.Lab)), 0o600); err != nil {
		t.Fatal(err)
	}
	sets, err := MachineSets(d.Lab, d.Topology, g0a.Call{Caller: "ua-a", Callee: "ua-b"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return RunContext{RunID: "20261207T120000Z-a1b2", Dir: t.TempDir(), Sets: sets}
}

func TestVMGates(t *testing.T) {
	for _, tc := range []struct {
		want   string
		answer func(where string, argv []string) (string, error, bool)
	}{
		{"precondition/boot-files: worker-a: cmdline", answerTo("dumpxml dravoip-lab-worker-a",
			"<domain><os><kernel>"+testKernel+"</kernel><initrd>"+lab.ImageDir+"/boot/initrd.img-"+testRelease+"</initrd><cmdline>ro</cmdline></os></domain>")},
		{"precondition/boot-files: ua-2: procCmdline", func(where string, argv []string) (string, error, bool) {
			return "root=x\n", nil, where == "ua-2" && argv[0] == "cat"
		}},
		{`precondition/clocksource: ua-1: "tsc"`, func(where string, argv []string) (string, error, bool) {
			return "tsc\n", nil, where == "ua-1" && strings.HasSuffix(argv[len(argv)-1], "current_clocksource")
		}},
		{"precondition/kernel-taint: worker-b: tainted is 1", func(where string, argv []string) (string, error, bool) {
			return "1\n", nil, where == "worker-b" && argv[len(argv)-1] == "/proc/sys/kernel/tainted"
		}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			f := newLabFake(t)
			f.answer = tc.answer
			d := testDeps(t, f)
			vms, _, why := vmGates(context.Background(), d, runSetup(t, d))
			if len(why) != 1 || !strings.HasPrefix(why[0], tc.want) || len(vms) != 5 {
				t.Fatalf("reasons %q; want one starting %q", why, tc.want)
			}
		})
	}
}

// A run on worker-c compares it with worker-c.json, which has the facts
// that create-worker-c read, and refuses a file without them.
func TestUseWorkerC(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	rec, err := labctl.VMFacts(t.Context(), d.env(), lab.WorkerC())
	if err != nil {
		t.Fatal(err)
	}
	built, file := d.Build.VMs, filepath.Join(t.TempDir(), "worker-c.json")
	writeJSONFile(t, file, []lab.VMRecord{rec})
	if err := d.UseWorkerC(file); err != nil {
		t.Fatal(err)
	}
	if sum, err := lab.FileSHA256(file); err != nil || d.workerC != sum {
		t.Errorf("worker-c's record has hash %q, want %q (%v)", d.workerC, sum, err)
	}
	vms, _, why := vmGates(t.Context(), d, runSetup(t, d))
	if _, ok := vms["worker-c"]; !ok || len(vms) != 5 || len(why) != 0 {
		t.Errorf("gates of %d VMs, worker-c's %t: %q", len(vms), ok, why)
	}
	if built[1].Name != "worker-a" {
		t.Error("the build's own records changed")
	}
	const one = `{"name": "worker-c", "boot": {"release": "6.12"}}`
	for _, text := range []string{`[]`, `[{"name": "worker-a", "boot": {"release": "6.12"}}]`, `[{"name": "worker-c"}]`, `[` + one + `, ` + one + `]`, `{`} {
		writeFile(t, file, text)
		if err := d.UseWorkerC(file); err == nil {
			t.Errorf("worker-c.json %s: no error", text)
		}
	}
}
