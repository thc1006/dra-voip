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
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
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
		case strings.HasPrefix(cmd, "sudo -n -- /var/lib/dravoip/runs/20261207T120000Z-ab12-tools/pidwatch -pid 4242 -timeout 50s -- rtpengine"):
			return "watching 4242\nexited 1000000000 1000200000\n", "", nil
		}
		return "", "", nil
	}
	d := Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b()}
	rc := RunContext{RunID: "20261207T120000Z-ab12", Dir: t.TempDir()}
	w, err := watchRelay(t.Context(), d, rc, 50*time.Second)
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
	if !slices.Equal(pushed, []string{"worker-a", "pidwatch", "/var/lib/dravoip/runs/20261207T120000Z-ab12-tools"}) {
		t.Errorf("pushed %q", pushed)
	}
	argvs := strings.Join(f.argvs(), "\n")
	for _, cmd := range []string{"delete pod relay-1 -n dravoip-g0b --wait=false", "rm -rf -- /var/lib/dravoip/runs/20261207T120000Z-ab12-tools"} {
		if !strings.Contains(argvs, cmd) {
			t.Errorf("no %q in\n%s", cmd, argvs)
		}
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "injections", "stop.readings.txt")); err != nil || !strings.HasPrefix(string(b), "watching 4242\n") {
		t.Errorf("readings %q, %v", b, err)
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
