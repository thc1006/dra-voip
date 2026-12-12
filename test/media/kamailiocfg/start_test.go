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
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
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

// g2 is a Kamailio that runs g2.cfg on the host network.
type g2 struct {
	t    *testing.T
	rt   *containers.Runtime
	name string
	sip  netip.AddrPort // where it listens for SIP over UDP
	// early holds the 101 to 199 responses to the last INVITE.
	early [][]byte
	// untilEarly makes invite return the first 101 to 199 response, or
	// nothing after 3 s.
	untilEarly bool
	// sent, when set, runs once request has sent its request.
	sent func()
}

// freePort returns a UDP port on 127.0.0.1 that nothing used a moment ago.
func freePort(t *testing.T) uint16 {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	return uint16(c.LocalAddr().(*net.UDPAddr).Port)
}

// startG2 starts g2.cfg, with extra appended, in the pinned image, and
// waits for its first SIP worker.
func startG2(t *testing.T, extra string) *g2 {
	t.Helper()
	// The g0a tag asks for containers, so a missing podman is a failure.
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "g2.cfg"), append(bytes.Clone(kamailio.G2), extra...), 0o644); err != nil {
		t.Fatal(err)
	}
	k := &g2{t: t, rt: rt, sip: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), freePort(t)),
		// Unique, so that test runs on one host do not meet.
		name: fmt.Sprintf("%sg2cfg-test-%d-%d", containers.Prefix, os.Getpid(), time.Now().UnixNano())}
	t.Cleanup(func() {
		if err := rt.Remove(context.Background(), k.name); err != nil {
			t.Error(err)
		}
	})
	err = rt.Start(t.Context(), containers.Spec{
		Name:        k.name,
		Image:       kamailiocfg.Image,
		Labels:      map[string]string{"io.dravoip.tool": "g2cfg-test"},
		HostNetwork: true,
		Mounts:      []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}},
		// Where the executor's volume holds the ctl socket.
		Tmpfs: []string{"/run/kamailio:rw,size=1m"},
		Args:  []string{"-f", "/cfg/g2.cfg", "-l", "udp:" + k.sip.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A Kamailio that exits at startup ends the wait at once.
	ready, exited := context.WithCancelCause(t.Context())
	go func() {
		code, err := rt.Wait(ready, k.name)
		exited(fmt.Errorf("kamailio exited with %d (%v)", code, err))
	}()
	err = g0a.WaitLog(ready, rt, k.name, "G2-READY", 30*time.Second)
	exited(nil)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// kamcmd runs an RPC over the ctl socket, as the executor does, and returns
// what kamcmd prints. kamcmd exits 0 on an RPC error too, so that fails here.
func (k *g2) kamcmd(cmd ...string) []byte {
	k.t.Helper()
	ctx, cancel := context.WithTimeout(k.t.Context(), 30*time.Second)
	defer cancel()
	out, err := k.rt.ExecOutput(ctx, k.name, append([]string{"kamcmd", "-s", "unix:/run/kamailio/kamailio_ctl"}, cmd...)...)
	if err != nil || bytes.HasPrefix(out, []byte("error")) {
		k.t.Fatalf("kamcmd %s: %v\n%s", strings.Join(cmd, " "), err, out)
	}
	return out
}

// TestG2Start starts g2.cfg in the pinned image. Unlike kamailio -c, that
// runs every module's init and the fixups.
func TestG2Start(t *testing.T) {
	k := startG2(t, "")
	// The gate starts closed and with no counter fault.
	for _, v := range []string{"auth_ready", "admfault"} {
		if got := rpcStructs(k.kamcmd("pv.shvGet", v)); len(got) != 1 || got[0]["type"] != "int" || got[0]["value"] != "0" {
			t.Errorf("pv.shvGet %s: %v, want the int 0", v, got)
		}
	}
	tables := map[string]map[string]string{}
	for _, tb := range rpcStructs(k.kamcmd("htable.listTables")) {
		tables[tb["name"]] = tb
	}
	for _, n := range []string{"cand", "tok", "admb", "adme"} {
		tb := tables[n]
		if tb == nil || tb["dbtable"] != "" || tb["dbmode"] != "0" || tb["expire"] != "0" || tb["dmqreplicate"] != "0" {
			t.Errorf("htable %s: %v, want one without a database, expiry or replication", n, tb)
		}
	}

	st, err := k.rt.State(t.Context(), k.name)
	if err != nil || !st.Running {
		t.Errorf("kamailio is not running: %+v, %v", st, err)
	}
	log, err := k.rt.Logs(t.Context(), k.name)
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
