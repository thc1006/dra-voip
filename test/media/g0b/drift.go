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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// hostRunDir is where a run keeps host outputs that name other people's
// tables and routes: the state directory, never the evidence.
func hostRunDir(d Deps, rc RunContext) string {
	return filepath.Join(d.StateDir, "builds", d.Build.BuildID, "host", "run-"+rc.RunID)
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// driftGates takes the gates on what changes on a host the lab shares:
// the lab's rules in table ip libvirt_network against those the build
// kept, and the route to each VM's management address, which must leave
// through lab-mgmt from the host's lab-mgmt address, with no gateway.
// ip route get looks rules up as a packet would, so a table such as
// Tailscale's 52 ahead of main shows. The full outputs stay in the state
// directory; lab/<stage> has only the lab's addresses and hashes.
func driftGates(ctx context.Context, d Deps, rc RunContext, h *HostFacts, stage string) (ran, why []string, err error) {
	priv, before := filepath.Join(hostRunDir(d, rc), stage), filepath.Join(rc.Dir, "lab", stage)
	for _, dir := range []string{priv, before} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, err
		}
	}
	ran = append(ran, "libvirt-rules", "mgmt-route")
	table, err := d.sudo(ctx, "nft", "-s", "list", "table", "ip", "libvirt_network")
	base, berr := os.ReadFile(filepath.Join(d.StateDir, "builds", d.Build.BuildID, "host", lab.LibvirtRulesFile))
	rules := lab.LibvirtLabRules(string(table), d.Lab)
	h.LibvirtRulesSHA256 = sha([]byte(rules))
	switch {
	case err != nil:
		why = append(why, reason("libvirt-rules", "%v", err))
	case berr != nil:
		why = append(why, reason("libvirt-rules", "no rules of the build to compare with: %v", berr))
	case rules != string(base):
		why = append(why, reason("libvirt-rules", "the lab's rules in table ip libvirt_network differ from the build's"))
	}
	if err := os.WriteFile(filepath.Join(priv, lab.LibvirtRulesFile), []byte(rules), 0o600); err != nil {
		return nil, nil, err
	}
	if tables, err := d.sudo(ctx, "nft", "list", "tables"); err == nil && !hasLine(tables, "table ip6 libvirt_network") {
		note := "table ip6 libvirt_network is missing; the lab uses IPv4 only\n"
		if err := os.WriteFile(filepath.Join(before, "notes.txt"), []byte(note), 0o600); err != nil {
			return nil, nil, err
		}
	}
	for name, argv := range map[string][]string{"ip-rule.txt": {"ip", "rule"}, "table52.json": {"ip", "-j", "route", "show", "table", "52"}} {
		out, err := d.host(ctx, argv...)
		// A host without Tailscale has no table 52.
		if err != nil && !lab.NoRouteTable(out, err) {
			return nil, nil, err
		}
		if err := os.WriteFile(filepath.Join(priv, name), out, 0o600); err != nil {
			return nil, nil, err
		}
	}
	for _, name := range d.Lab.Names() {
		v, _ := d.Lab.VM(name)
		out, err := d.host(ctx, "ip", "-j", "route", "get", v.Mgmt.String())
		r := RouteCheck{Addr: v.Mgmt, RawSHA256: sha(out)}
		if err == nil {
			r.OK, err = viaMgmt(out, d.Lab)
		}
		if err != nil || !r.OK {
			why = append(why, reason("mgmt-route", "%v does not leave through %s from %v", v.Mgmt, lab.MgmtBridge, d.Lab.MgmtGateway))
		}
		if werr := os.WriteFile(filepath.Join(priv, "route-get-"+v.Mgmt.String()+".json"), out, 0o600); werr != nil {
			return nil, nil, werr
		}
		h.Routes = append(h.Routes, r)
	}
	b, err := json.MarshalIndent(h.Routes, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(before, "routes.json"), append(b, '\n'), 0o600)
	}
	return ran, why, err
}

// hasLine reports whether out has line as a whole line.
func hasLine(out []byte, line string) bool {
	return slices.Contains(strings.Split(string(out), "\n"), line)
}

// viaMgmt reports whether ip -j route get gave one route out of the
// lab-mgmt bridge from the lab host's address on it, with no gateway.
func viaMgmt(js []byte, l lab.Lab) (bool, error) {
	var routes []struct {
		Dev, Prefsrc, Gateway string
	}
	if err := json.Unmarshal(js, &routes); err != nil {
		return false, fmt.Errorf("ip route get JSON: %w", err)
	}
	return len(routes) == 1 && routes[0].Dev == lab.MgmtBridge && routes[0].Prefsrc == l.MgmtGateway.String() &&
		routes[0].Gateway == "", nil
}
