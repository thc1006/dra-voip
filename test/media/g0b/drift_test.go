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

	"github.com/thc1006/dra-voip/test/media/lab"
)

// driftRun runs driftGates on f with the build's rules from the healthy
// table and returns the run's directory too.
func driftRun(t *testing.T, f *labFake) (RunContext, Deps, HostFacts, []string) {
	d := testDeps(t, f)
	host := filepath.Join(d.StateDir, "builds", d.Build.BuildID, "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, lab.LibvirtRulesFile), []byte(lab.LibvirtLabRules(libvirtTable, d.Lab)), 0o600); err != nil {
		t.Fatal(err)
	}
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: t.TempDir()}
	var h HostFacts
	ran, why, err := driftGates(context.Background(), d, rc, &h, "before")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"libvirt-rules", "mgmt-route", "media-path"}; !slices.Equal(ran, want) || slices.ContainsFunc(want, func(g string) bool { return !slices.Contains(lab.GateNames, g) }) {
		t.Errorf("ran %q, want %q, each in GateNames", ran, want)
	}
	return rc, d, h, why
}

func TestGateDriftPass(t *testing.T) {
	_, _, h, why := driftRun(t, newLabFake(t))
	if len(why) > 0 || len(h.Routes) != 5 || !h.Routes[4].OK || h.LibvirtRulesSHA256 == "" {
		t.Errorf("a healthy host: %q, %+v", why, h)
	}
}

func TestGateOnlyIPv6TableMissing(t *testing.T) {
	f := newLabFake(t)
	f.answer = answerTo("nft list tables", "table bridge dravoip_lab\ntable ip libvirt_network\n")
	rc, _, _, why := driftRun(t, f)
	if len(why) > 0 {
		t.Errorf("reasons %q, want none", why)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/before/notes.txt")); err != nil || !strings.Contains(string(b), "ip6 libvirt_network") {
		t.Errorf("notes.txt: %q, %v", b, err)
	}
}

func TestGateDriftNoTable52(t *testing.T) {
	// A host without Tailscale: ip prints [] and exits 2.
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		msg := "Error: ipv4: FIB table does not exist.\n"
		return "[]\n", &lab.ExitError{Code: 2, Stderr: msg}, strings.Join(argv, " ") == "ip -j route show table 52"
	}
	rc, d, _, why := driftRun(t, f)
	if len(why) > 0 {
		t.Errorf("reasons %q, want none", why)
	}
	b, err := os.ReadFile(filepath.Join(hostRunDir(d, rc), "before", "table52.json"))
	if err != nil || string(b) != "[]\n" {
		t.Errorf("table52.json: %q, %v", b, err)
	}
}

func TestGateLibvirtRulesChanged(t *testing.T) {
	f := newLabFake(t)
	f.answer = answerTo("list table ip libvirt_network", "table ip libvirt_network {\n\tchain guest_nat {\n\t}\n}\n")
	_, _, _, why := driftRun(t, f)
	if len(why) != 1 || !strings.HasPrefix(why[0], "precondition/libvirt-rules: ") {
		t.Errorf("reasons %q, want libvirt-rules", why)
	}
}

func TestGateRouteDiverted(t *testing.T) {
	for out, bad := range map[string]bool{
		`[{"dst":"10.78.0.21","dev":"tailscale0","prefsrc":"100.64.0.2"}]`:                      true,
		`[{"dst":"10.78.0.21","gateway":"10.78.0.254","dev":"lab-mgmt","prefsrc":"10.78.0.1"}]`: true,
		`[{"dst":"10.78.0.21","dev":"lab-mgmt","prefsrc":"10.78.0.9"}]`:                         true,
		`[{"dst":"10.78.0.21","dev":"lab-mgmt","prefsrc":"10.78.0.1","flags":[]}]`:              false,
	} {
		f := newLabFake(t)
		f.answer = answerTo("route get 10.78.0.21", out)
		_, _, h, why := driftRun(t, f)
		want := []string{}
		if bad {
			want = []string{"precondition/mgmt-route: 10.78.0.21 does not leave through lab-mgmt from 10.78.0.1"}
		}
		if strings.Join(why, "|") != strings.Join(want, "|") {
			t.Errorf("%s: reasons %q, want %q", out, why, want)
		}
		if why := strings.Join(why, " "); strings.Contains(why, "tailscale0") || strings.Contains(why, "100.64") {
			t.Errorf("a reason names another interface: %s", why)
		}
		if h.Routes[3].OK == bad {
			t.Errorf("%s: route of ua-1 OK %v", out, h.Routes[3].OK)
		}
	}
}

func TestGateMediaPath(t *testing.T) {
	const tailscale = "5270:\tfrom all lookup 52\n"
	for _, tc := range []struct{ name, cmd, out, want string }{
		{"host address", "addr show dev lab-media", `[{"ifname":"lab-media","addr_info":[{"family":"inet","local":"10.77.0.1","prefixlen":24}]}]`, "the host has an IPv4 address on lab-media"},
		{"no JSON", "addr show dev lab-media", "", "ip addr JSON of lab-media"},
		{"rule to a prefix", "ip rule", tailscale + "100:\tfrom all to 10.77.0.0/24 lookup 52\n", "an ip rule sends addresses of lab-media to table 52"},
		{"rule from an address", "ip rule", "100:\tfrom 10.77.0.21 lookup 52\n", "an ip rule sends addresses of lab-media to table 52"},
		{"rule with a protocol", "ip rule", "100:\tfrom all to 10.77.0.0/24 lookup 52 proto static\n", "an ip rule sends addresses of lab-media to table 52"},
		{"rule with a suppressor", "ip rule", "100:\tfrom 10.77.0.0/24 lookup 52 suppress_prefixlength 0\n", "an ip rule sends addresses of lab-media to table 52"},
		{"no rules", "ip rule", "\n", "ip rule printed no rule"},
		{"rule for table 520", "ip rule", "100:\tfrom all to 10.77.0.0/24 lookup 520\n", ""},
		{"rule for another table", "ip rule", tailscale + "100:\tfrom all to 10.77.0.0/24 lookup main\n", ""},
		{"rule for other addresses", "ip rule", "100:\tfrom 10.76.0.0/16 lookup 52\n", ""},
		{"rule against", "ip rule", "100:\tnot from 10.77.0.0/24 lookup 52\n", ""},
		{"route", "ip -j route show table 52", `[{"dst":"10.77.0.0/16","dev":"tailscale0"}]`, "routes of table 52 that overlap the lab networks: 1; table52.json has them"},
		{"unreadable route", "ip -j route show table 52", `[{"dst":"100.64.0.7/x"}]`, "the routes of table 52 cannot be read; table52.json has them"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLabFake(t)
			f.answer = answerTo(tc.cmd, tc.out)
			_, _, _, why := driftRun(t, f)
			if tc.want == "" && len(why) > 0 || tc.want != "" && (len(why) != 1 || !strings.HasPrefix(why[0], "precondition/media-path: "+tc.want)) {
				t.Errorf("reasons %q, want %q", why, tc.want)
			}
		})
	}
}

func TestRouteEvidenceMasked(t *testing.T) {
	rc, d, _, _ := driftRun(t, newLabFake(t))
	priv := filepath.Join(hostRunDir(d, rc), "before")
	for _, name := range []string{"ip-rule.txt", "table52.json", "media-addr.json", "route-get-10.78.0.21.json", lab.LibvirtRulesFile} {
		if _, err := os.Stat(filepath.Join(priv, name)); err != nil {
			t.Errorf("state directory: %v", err)
		}
	}
	err := filepath.WalkDir(rc.Dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if s := string(b); strings.Contains(s, "tailscale0") || strings.Contains(s, "lookup 52") || strings.Contains(s, "192.168.122") {
			t.Errorf("%s holds host routes or tables: %s", p, s)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/before/routes.json"))
	if err != nil || !strings.Contains(string(b), `"10.78.0.22"`) || !strings.Contains(string(b), `"rawSHA256"`) {
		t.Errorf("routes.json: %s, %v", b, err)
	}
}
