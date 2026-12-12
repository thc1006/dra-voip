//go:build g0a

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

package kamailiocfg_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

// rpcStructs reads what kamcmd prints of an RPC reply: { key: value }
// blocks. An error reply has none.
func rpcStructs(out []byte) []map[string]string {
	var all []map[string]string
	for l := range strings.Lines(string(out)) {
		l = strings.TrimSpace(l)
		switch {
		case l == "{":
			all = append(all, map[string]string{})
		case l != "}" && len(all) > 0:
			k, v, _ := strings.Cut(l, ":")
			all[len(all)-1][k] = strings.TrimSpace(v)
		}
	}
	return all
}

// TestG2Start starts g2.cfg in the pinned image. Unlike kamailio -c, that
// runs every module's init and the fixups.
func TestG2Start(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "g2.cfg"), kamailio.G2, 0o644); err != nil {
		t.Fatal(err)
	}
	// Unique, so that test runs on one host do not meet.
	name := fmt.Sprintf("%sg2cfg-test-%d", containers.Prefix, os.Getpid())
	t.Cleanup(func() {
		if err := rt.Remove(context.Background(), name); err != nil {
			t.Error(err)
		}
	})
	err = rt.Start(t.Context(), containers.Spec{
		Name:   name,
		Image:  kamailiocfg.Image,
		Labels: map[string]string{"io.dravoip.tool": "g2cfg-test"},
		Mounts: []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}},
		// Where the executor's volume holds the ctl socket.
		Tmpfs: []string{"/run/kamailio:rw,size=1m"},
		Args:  []string{"-f", "/cfg/g2.cfg"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A Kamailio that exits at startup ends the wait at once.
	ready, exited := context.WithCancelCause(t.Context())
	go func() {
		code, err := rt.Wait(ready, name)
		exited(fmt.Errorf("kamailio exited with %d (%v)", code, err))
	}()
	err = g0a.WaitLog(ready, rt, name, "G2-READY", 30*time.Second)
	exited(nil)
	if err != nil {
		t.Fatal(err)
	}

	rpc := func(cmd ...string) []map[string]string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		out, err := rt.ExecOutput(ctx, name, append([]string{"kamcmd", "-s", "unix:/run/kamailio/kamailio_ctl"}, cmd...)...)
		if err != nil {
			t.Fatalf("kamcmd %s: %v", strings.Join(cmd, " "), err)
		}
		all := rpcStructs(out)
		if len(all) == 0 {
			t.Fatalf("kamcmd %s: %s", strings.Join(cmd, " "), out)
		}
		return all
	}
	// The gate starts closed and with no counter fault.
	for _, v := range []string{"auth_ready", "admfault"} {
		if got := rpc("pv.shvGet", v); len(got) != 1 || got[0]["type"] != "int" || got[0]["value"] != "0" {
			t.Errorf("pv.shvGet %s: %v, want the int 0", v, got)
		}
	}
	tables := map[string]map[string]string{}
	for _, tb := range rpc("htable.listTables") {
		tables[tb["name"]] = tb
	}
	for _, n := range []string{"cand", "tok", "admb", "adme"} {
		tb := tables[n]
		if tb == nil || tb["dbtable"] != "" || tb["dbmode"] != "0" || tb["expire"] != "0" || tb["dmqreplicate"] != "0" {
			t.Errorf("htable %s: %v, want one without a database, expiry or replication", n, tb)
		}
	}

	st, err := rt.State(t.Context(), name)
	if err != nil || !st.Running {
		t.Errorf("kamailio is not running: %+v, %v", st, err)
	}
	log, err := rt.Logs(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(string(log)) {
		// At init the module looks for the default set, and there is no set.
		if strings.Contains(l, "select_rtpp_set(): no rtpp_set_list->rset_first") {
			continue
		}
		if strings.Contains(l, " ERROR: ") || strings.Contains(l, " CRITICAL: ") || strings.Contains(l, " ALERT: ") {
			t.Errorf("kamailio logged %s", l)
		}
	}
}
