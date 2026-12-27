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

package g0a

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// registrarCfg is a Kamailio that asks for credentials on REGISTER and on
// the INVITE that starts a call.
const registrarCfg = `#!KAMAILIO
debug=2
log_stderror=yes
children=2
listen=udp:%s:5060
loadmodule "tm.so"
loadmodule "sl.so"
loadmodule "rr.so"
loadmodule "pv.so"
loadmodule "xlog.so"
loadmodule "textops.so"
loadmodule "siputils.so"
loadmodule "usrloc.so"
loadmodule "registrar.so"
loadmodule "auth.so"
event_route[core:worker-one-init] {
	xlog("L_NOTICE", "REGISTRAR-READY\n");
}
request_route {
	if (has_totag()) {
		loose_route();
		t_relay();
		exit;
	}
	if (is_method("REGISTER")) {
		if (!pv_www_authenticate("voip.test", "%[2]s", "0")) {
			www_challenge("voip.test", "0");
			exit;
		}
		save("location");
		exit;
	}
	if (is_method("INVITE")) {
		if (!pv_proxy_authenticate("voip.test", "%[2]s", "0")) {
			proxy_challenge("voip.test", "0");
			exit;
		}
		consume_credentials();
		remove_hf("Route");
		record_route();
		if (!lookup("location")) {
			sl_send_reply("404", "Not Found");
			exit;
		}
		t_relay();
	}
}
`

// TestRegistrarCall has real pjsuas register and call through a registrar
// that challenges them; no file of the run directory may hold the password.
func TestRegistrarCall(t *testing.T) {
	t.Chdir("../../..")
	useProc(t, "/proc")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	const secret = "zq-secret-7f3a"
	topo := topology.G0a()
	topo.Registrar, topo.Realm = netip.MustParseAddr("10.77.10.40"), "voip.test"
	for i := range topo.UAs {
		topo.UAs[i].Auth = &topology.Auth{User: topo.UAs[i].Name, Password: secret}
	}
	cfg := t.TempDir()
	if err := os.Chmod(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "registrar.cfg"), fmt.Appendf(nil, registrarCfg, topo.Registrar, secret), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Call{"ua-a", "ua-b", 10 * time.Second}
	callerArgs, err := CallerArgs(topo, c)
	if err != nil {
		t.Fatal(err)
	}
	calleeArgs, _ := CalleeArgs(topo, c)
	d := defaultDeps(rt, TcpdumpFor(rt))
	d.extra = 1
	dir := filepath.Join(t.TempDir(), "run")
	s, runErr := runWith(t.Context(), d, topo, dir, lab.NewRunID(), c, func(ctx context.Context, r *runner) error {
		reg := containers.Spec{Name: containerName(topo, "registrar"), Image: kamailiocfg.Image, Labels: r.labels, Network: topo.Network,
			IP: topo.Registrar, Args: []string{"-f", "/cfg/registrar.cfg"}, Mounts: []containers.Mount{{Host: cfg, Container: "/cfg", ReadOnly: true}}}
		if err := r.start(ctx, reg, nil); err != nil {
			return err
		}
		if err := WaitLog(ctx, rt, reg.Name, "REGISTRAR-READY", 30*time.Second); err != nil {
			return err
		}
		return r.call(ctx, c, callerArgs, calleeArgs, nil)
	})
	if runErr != nil {
		t.Errorf("run: %v", runErr)
	}
	run, err := Evidence(EvidenceInput{Dir: dir, CaseID: "M01", Topology: topo, Call: c, Session: s, Runtime: rt})
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"run.json": run, "session.json": s, "topology.json": topo, "errors.json": fmt.Sprint(runErr)} {
		b, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		"ua-a/out/pjsua.log": "registration success", "ua-b/out/pjsua.log": "registration success",
		"capture/bridge.pcap": "Proxy-Authorization: Digest", "run.json": "--password=***", "g0run.log": "--password=***",
	}
	if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("%s has the password", rel)
		}
		if w := want[rel]; w != "" && strings.Contains(string(b), w) {
			delete(want, rel)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(want) > 0 {
		t.Errorf("not found in the run directory: %v", want)
	}
}
