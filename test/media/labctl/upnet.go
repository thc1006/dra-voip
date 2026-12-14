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
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// xmlDir is where up keeps the libvirt XML it defines.
func (u *upRun) xmlDir() (string, error) {
	d := filepath.Join(u.a.dir(), "xml")
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	return d, nil
}

// forward records net.ipv4.ip_forward, which must stay 1.
func (u *upRun) forward(phase string) error {
	v, err := readHostInt("proc/sys/net/ipv4/ip_forward")
	if err != nil {
		return err
	}
	u.rec.Forwarding = append(u.rec.Forwarding, lab.ForwardRead{Phase: phase, Value: int(v)})
	if v != 1 {
		return fmt.Errorf("net.ipv4.ip_forward is %d %s", v, phase)
	}
	return nil
}

// networks defines and starts lab-mgmt and lab-media, persistent and
// marked with this build, and checks that neither bridge passes frames
// to the IP layer's netfilter hooks.
func networks(ctx context.Context, u *upRun) error {
	dir, err := u.xmlDir()
	if err != nil {
		return err
	}
	for _, n := range u.e.Lab.Networks() {
		x, err := lab.NetworkXML(n, u.rec.BuildID, commit)
		if err != nil {
			return err
		}
		p := filepath.Join(dir, n.Name+".xml")
		if err := os.WriteFile(p, x, 0o600); err != nil {
			return err
		}
		if err := u.a.Intent(Resource{Kind: KindNetwork, Name: n.Name}); err != nil {
			return err
		}
		if _, err := u.e.virsh(ctx, "net-define", p); err != nil {
			return err
		}
		if n.Name == lab.MgmtNetwork {
			if err := u.forward("before net-start of " + n.Name); err != nil {
				return err
			}
		}
		if _, err := u.e.virsh(ctx, "net-start", n.Name); err != nil {
			return err
		}
		if n.Name == lab.MgmtNetwork {
			if err := u.forward("after net-start of " + n.Name); err != nil {
				return err
			}
		}
		out, err := u.e.virsh(ctx, "net-dumpxml", n.Name)
		if err != nil {
			return err
		}
		var got networkXML
		if err := xml.Unmarshal(out, &got); err != nil || got.Name != n.Name || !uuidRE.MatchString(got.UUID) || got.Bridge.Name != n.Bridge {
			return fmt.Errorf("network %s reads back as %+v: %v", n.Name, got, err)
		}
		if m, err := lab.ParseLabMetadata(out); err != nil || m.Build != u.rec.BuildID {
			return fmt.Errorf("network %s reads back with build %q: %v", n.Name, m.Build, err)
		}
		if err := u.a.Created(Resource{Kind: KindNetwork, Name: n.Name, Detail: map[string]string{"uuid": got.UUID, "bridge": got.Bridge.Name}}); err != nil {
			return err
		}
		u.rec.Networks = append(u.rec.Networks, lab.NetRecord{Name: n.Name, UUID: got.UUID, Bridge: got.Bridge.Name})
	}
	for _, n := range u.e.Lab.Networks() {
		out, _, err := u.e.Exec(ctx, []string{"ip", "-d", "-j", "link", "show", n.Bridge}, nil)
		if err != nil {
			return fmt.Errorf("ip link show %s: %w", n.Bridge, err)
		}
		_, f, err := bridgenf.ParseLink(out)
		if err != nil {
			return err
		}
		if f != (bridgenf.Flags{}) {
			return fmt.Errorf("bridge %s passes frames to netfilter: %+v", n.Bridge, f)
		}
	}
	// Each G0b run compares the lab's rules in libvirt's table with these.
	out, err := u.e.sudo(ctx, "nft", "-s", "list", "table", "ip", "libvirt_network")
	if err != nil {
		return err
	}
	rules := lab.LibvirtLabRules(string(out), u.e.Lab)
	if rules == "" {
		return fmt.Errorf("table ip libvirt_network has no rule for %s", lab.MgmtBridge)
	}
	return os.WriteFile(filepath.Join(u.a.dir(), "host", lab.LibvirtRulesFile), []byte(rules), 0o600)
}

// table loads the lab's bridge table, with each UA VM's tap limited to
// its media addresses, from stdin, never from a file path root would
// read, and records the listing as loaded so that down can tell it is
// still this table.
func table(ctx context.Context, u *upRun) error {
	cfg := lab.TableConfig{ProbeTap: lab.MediaTap("ua-1")}
	for _, v := range u.e.Lab.VMs {
		if v.Role == lab.RoleUA {
			cfg.UATaps = append(cfg.UATaps, lab.Tap{Name: lab.MediaTap(v.Name), IPs: v.Media})
		}
	}
	text := lab.LabTable(cfg)
	if err := os.WriteFile(filepath.Join(u.a.dir(), "table.nft"), []byte(text), 0o600); err != nil {
		return err
	}
	if err := lab.LintTable(text, cfg.Taps()); err != nil {
		return err
	}
	if err := u.a.Intent(Resource{Kind: KindTable, Name: tableName}); err != nil {
		return err
	}
	c, err := lab.Sudo(lab.SudoCall{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(text)}, u.e.StateDir)
	if err != nil {
		return err
	}
	if _, _, err := u.e.Exec(ctx, c.Argv, c.Stdin); err != nil {
		return fmt.Errorf("sudo nft -f -: %w", err)
	}
	listing, err := u.e.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab")
	if err != nil {
		return err
	}
	if err := checkTableListing(string(listing), labTaps(u.e.Lab)); err != nil {
		return fmt.Errorf("the loaded lab table lists as no lab table: %w", err)
	}
	return u.a.Created(Resource{Kind: KindTable, Name: tableName, Detail: map[string]string{"sha256": hexSHA256(listing)}})
}

// injector makes the injection point on lab-media.
func injector(ctx context.Context, u *upRun) error {
	r := Resource{Kind: KindInjector, Name: lab.InjectorNetns}
	if err := u.a.Intent(r); err != nil {
		return err
	}
	for _, c := range u.e.Lab.InjectorUp() {
		if _, err := u.e.sudo(ctx, c...); err != nil {
			return err
		}
	}
	return u.a.Created(r)
}
