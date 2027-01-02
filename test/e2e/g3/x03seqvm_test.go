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

package g3

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runX03SeqVM runs x03seqvm.sh in a directory of its own, where container
// kamailio, executor or postgres is process pid until that ends, and then c2.
func runX03SeqVM(t *testing.T, pid string, args ...string) (string, error) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	script, err := os.ReadFile("x03seqvm.sh")
	if err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(dir, "x03seqvm.sh"):   string(script),
		filepath.Join(dir, "etcd.sh"):       "#!/bin/sh\necho \"etcd.sh $*\"\n",
		filepath.Join(dir, "relay-node"):    "10.78.0.11\n",
		filepath.Join(dir, "log", "0.log"):  "a\n",
		filepath.Join(dir, "log", "2.log"):  "b\n",
		filepath.Join(dir, "log", "10.log"): "c stderr F x\nd\n",
		filepath.Join(bin, "ssh"):           "#!/bin/sh\necho \"ssh $*\"\n",
		filepath.Join(bin, "crictl"): `#!/bin/sh
case "$*" in
ps*) if kill -0 ` + pid + ` 2>/dev/null; then echo c1; else echo c2; fi ;;
*.info.pid*) echo ` + pid + ` ;;
*logPath*c1) echo ` + dir + `/log/2.log ;;
*logPath*c2) echo ` + dir + `/log/10.log ;;
"logs c2") echo G2-READY ;;
exec*) echo "crictl $*" ;;
esac
`,
	})
	cmd := exec.Command(filepath.Join(dir, "x03seqvm.sh"), args...)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func TestX03SeqVM(t *testing.T) {
	t.Parallel()
	runs := fmt.Sprint(os.Getpid())
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"logs", "kamailio"}, "a\nb\nc stderr F x\nd\n"},
		{[]string{"dbset", "1002"}, "crictl exec c1 psql -h /run/postgresql -U kamailio -d kamailio -tAc SELECT count(*) FROM rtpengine WHERE setid = 1002\n"},
		{[]string{"snapshot", "s1"}, "etcd.sh snapshot s1\n"},
	} {
		if got, err := runX03SeqVM(t, runs, c.args...); err != nil || got != c.want {
			t.Errorf("%q: %q, %v; want %q", c.args, got, err, c.want)
		}
	}
	if got, err := runX03SeqVM(t, runs, "kubelet", "stop"); err != nil || !strings.HasSuffix(got, "dravoip@10.78.0.11 stop\n") {
		t.Errorf("kubelet stop: %q, %v", got, err)
	}
	for _, args := range [][]string{{}, {"dbset", "1;x"}, {"kubelet", "restart"}, {"kill"}, {"other"}} {
		if got, err := runX03SeqVM(t, runs, args...); err == nil || !strings.HasPrefix(got, "usage:") {
			t.Errorf("%q: %q, %v; want the usage", args, got, err)
		}
	}
}

// kill ends the container's process and returns once the next one runs.
func TestX03SeqVMKill(t *testing.T) {
	t.Parallel()
	sleep := exec.Command("sleep", "60")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- sleep.Wait() }()
	out, err := runX03SeqVM(t, fmt.Sprint(sleep.Process.Pid), "kill", "kamailio")
	if err != nil || out != "c\n" {
		_ = sleep.Process.Kill()
		t.Errorf("kill: %q, %v; want the time c", out, err)
	}
	if err := <-done; err == nil || err.Error() != "signal: killed" {
		t.Errorf("the container ended with %v, want SIGKILL", err)
	}
}
