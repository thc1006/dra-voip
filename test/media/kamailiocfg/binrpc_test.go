//go:build g0a && linux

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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

// binrpcCfg has the tables and the variable the executor reads, and a table
// of 5000 keys whose dump is over 32 KB in all, in structs under 8 KB each.
const binrpcCfg = `#!KAMAILIO
debug=2
log_stderror=yes
children=1
disable_tcp=yes
auto_aliases=no
max_while_loops=5000
listen=udp:127.0.0.1:5060

loadmodule "tm.so"
loadmodule "rr.so"
loadmodule "pv.so"
loadmodule "xlog.so"
loadmodule "htable.so"
loadmodule "dialog.so"
loadmodule "ctl.so"

modparam("htable", "htable", "admb=>size=8;initval=0;")
modparam("htable", "htable", "big=>size=8;")
modparam("pv", "shvset", "admfault=i:0")
modparam("ctl", "binrpc", "unix:/cfg/ctl")

event_route[htable:mod-init] {
	$var(i) = 0;
	while ($var(i) < 5000) {
		$sht(big=>k$var(i)) = $var(i);
		$var(i) = $var(i) + 1;
	}
}

event_route[core:worker-one-init] {
	xlog("L_NOTICE", "BINRPC-READY\n");
}

request_route {
	drop;
}
`

// TestBinrpc calls the ctl socket of Kamailio in the pinned image.
func TestBinrpc(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "binrpc.cfg"), []byte(binrpcCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	// A unique name and no network, so that it can run next to G0a.
	name := fmt.Sprintf("dravoip-binrpc-test-%d", os.Getpid())
	err = rt.Start(t.Context(), containers.Spec{Name: name, Image: kamailiocfg.Image,
		Labels: map[string]string{"io.dravoip.tool": "binrpc-test"}, AsCaller: true, FollowLogs: true,
		Mounts: []containers.Mount{{Host: dir, Container: "/cfg"}}, Args: []string{"-f", "/cfg/binrpc.cfg"}})
	t.Cleanup(func() { containertest.Remove(t, rt, name) })
	if err != nil {
		t.Fatal(err)
	}
	if err := g0a.WaitLog(t.Context(), rt, name, "BINRPC-READY", time.Minute); err != nil {
		t.Fatal(err)
	}
	c, err := binrpc.Dial(t.Context(), filepath.Join(dir, "ctl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	call := func(method string, params ...any) []binrpc.Value {
		t.Helper()
		vals, err := c.Call(t.Context(), method, params...)
		if err != nil {
			t.Fatal(err)
		}
		return vals
	}

	up := call("core.uptime")
	if len(up) != 1 || member(t, up[0], "uptime").Kind != binrpc.Int || member(t, up[0], "now").Str == "" {
		t.Errorf("core.uptime: %+v", up)
	}
	// ctl sends a long as a double.
	if total := member(t, call("core.shmmem")[0], "total"); total.Kind != binrpc.Double || total.Double <= 0 {
		t.Errorf("core.shmmem: total %+v, want a double above 0", total)
	}

	// Ints of no, one and four bytes.
	keys := map[string]int32{"s0": 0, "s1": 7, "s2": 0x12345678}
	for k, v := range keys {
		call("htable.seti", "admb", k, int(v))
		if got := member(t, member(t, call("htable.get", "admb", k)[0], "item"), "value"); got.Kind != binrpc.Int || got.Int != v {
			t.Errorf("htable.get admb %s: value %+v, want %d", k, got, v)
		}
	}
	got := dump(t, call("htable.dump", "admb"))
	for k, v := range keys {
		if got[k].Kind != binrpc.Int || got[k].Int != v || len(got) != len(keys) {
			t.Errorf("htable.dump admb: %s is %+v, want %d of %d keys", k, got[k], v, len(keys))
		}
	}
	if got := dump(t, call("htable.dump", "big")); len(got) != 5000 || got["k4999"].Int != 4999 {
		t.Errorf("htable.dump big: %d keys, k4999 %+v; want 5000", len(got), got["k4999"])
	}

	call("pv.shvSet", "admfault", "int", 1)
	if v := member(t, call("pv.shvGet", "admfault")[0], "value"); v.Int != 1 {
		t.Errorf("pv.shvGet admfault: value %+v, want 1", v)
	}
	if got := call("dlg.list"); len(got) != 0 {
		t.Errorf("dlg.list without calls: %+v", got)
	}

	// ctl's top level holds 32 KB.
	if got := call("core.echo", strings.Repeat("a", 30000)); len(got) != 1 || len(got[0].Str) != 30000 {
		t.Errorf("core.echo of 30000 bytes: %d values", len(got))
	}
	for _, args := range [][]any{{"htable.get", "admb", "nokey"}, {"no.such.method"}, {"core.echo", strings.Repeat("a", 33000)}} {
		_, err := c.Call(t.Context(), args[0].(string), args[1:]...)
		if f, ok := errors.AsType[*binrpc.Fault](err); !ok || f.Code != 500 {
			t.Errorf("%s: got %.80v, want fault 500", args[0], err)
		}
	}
	// A fault leaves the connection in use.
	call("core.uptime")
}

func member(t *testing.T, v binrpc.Value, name string) binrpc.Value {
	t.Helper()
	for _, m := range v.Members {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("no member %q in %+v", name, v)
	return binrpc.Value{}
}

// dump returns the value of each key in a reply of htable.dump: per slot, a
// struct whose slot member lists the keys (htable.c L1973 to L1999).
func dump(t *testing.T, slots []binrpc.Value) map[string]binrpc.Value {
	t.Helper()
	keys := map[string]binrpc.Value{}
	for _, s := range slots {
		for _, item := range member(t, s, "slot").Members {
			keys[member(t, item, "name").Str] = member(t, item, "value")
		}
	}
	return keys
}
