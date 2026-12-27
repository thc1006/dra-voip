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

package labctl

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// The etcd commands run etcd.sh on cp and print the step as JSON.
func TestMainEtcd(t *testing.T) {
	tempHome(t)
	h, e := baseLab(t)
	if s, err := LoadState(e.StateDir); err != nil || s.Pending.Publish() != nil {
		t.Fatal(err)
	}
	old := newEnv
	newEnv = func(flags, io.Writer) Env { return e }
	t.Cleanup(func() { newEnv = old })
	script, err := labfiles.Files.ReadFile("vm/etcd.sh")
	if err != nil {
		t.Fatal(err)
	}
	exec := e.Exec
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "ssh" && string(stdin) != string(script) {
			t.Errorf("%q got other stdin than etcd.sh", argv)
		}
		return exec(ctx, argv, stdin)
	}
	const cp = "cp sudo -n bash -s -- "
	h.run[cp+"snapshot d14"], h.run[cp+"restore d14"] = `{"revision": 7}`+"\n", `{"revision": 7}`+"\n"
	for _, op := range []string{"snapshot", "restore"} {
		code, stdout, stderr := mainRun("etcd-"+op, "-state", e.StateDir, "-name", "d14")
		var st EtcdStep
		if err := json.Unmarshal([]byte(stdout), &st); code != 0 || err != nil || st.Op != op || st.Name != "d14" ||
			string(st.Snapshot) != `{"revision":7}` || st.Started.IsZero() || st.Ended.Before(st.Started) {
			t.Errorf("etcd-%s: exit %d, %s, step %+v, %v", op, code, stderr, st, err)
		}
	}
	h.vmFail[cp+"restore d14"] = &lab.ExitError{Code: 1, Stderr: "the API server is not ready"}
	if code, stdout, stderr := mainRun("etcd-restore", "-state", e.StateDir, "-name", "d14"); code != 1 || !strings.Contains(stdout, `"started"`) || !strings.Contains(stderr, "not ready") {
		t.Errorf("a restore that fails: exit %d, stdout %q, %s; want 1, its times and why", code, stdout, stderr)
	}
}

// Only a restore marks the build for a revert, and one that fails does too.
func TestEtcdMarks(t *testing.T) {
	h, e := runningLab(t)
	h.run["cp sudo -n bash -s -- snapshot d14"] = "{}\n"
	h.vmFail["cp sudo -n bash -s -- restore d14"] = &lab.ExitError{Code: 1}
	for _, c := range []struct{ op, mark string }{{"snapshot", ""}, {"restore", "etcd-restore cp d14"}} {
		if _, err := Etcd(t.Context(), e, testBuild, c.op, "d14"); (err != nil) != (c.op == "restore") {
			t.Fatalf("%s: %v", c.op, err)
		}
		n, err := ReadNeedsRevert(e.StateDir, testBuild)
		if err != nil || (n == nil) != (c.mark == "") || n != nil && n.RunID != c.mark {
			t.Errorf("needs-revert after the %s is %+v, %v; want run %q", c.op, n, err, c.mark)
		}
	}
}

func TestEtcdRefuses(t *testing.T) {
	h, e := runningLab(t)
	for _, name := range []string{"", "D14", "-x", "a/b", "d14;x"} {
		if _, err := Etcd(t.Context(), e, testBuild, "snapshot", name); err == nil {
			t.Errorf("snapshot %q: no error", name)
		}
	}
	if _, err := Etcd(t.Context(), e, "lab-20260101T000000Z-1", "snapshot", "d14"); err == nil {
		t.Error("snapshot on another build's cp: no error")
	}
	if i := slices.IndexFunc(h.ssh, func(c string) bool { return strings.Contains(c, "bash") }); i >= 0 {
		t.Errorf("cp ran %q", h.ssh[i])
	}
}
