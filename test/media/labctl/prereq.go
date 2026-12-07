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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func hexSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ReadHostState reads the lab host without writing anything. HostState
// keeps only hashes and a count of outputs that name other people's
// tables, rules and routes; HostRaw has them whole, for host/. The read
// of before:prereq also lists /etc as the baseline of the residue check.
func ReadHostState(ctx context.Context, e Env, phase string) (lab.HostState, HostRaw, error) {
	s := lab.HostState{At: e.Now().UTC(), Phase: phase}
	raw := HostRaw{Phase: phase}
	var err error
	run := func(argv ...string) []byte {
		if err != nil {
			return nil
		}
		var out []byte
		out, _, err = e.Exec(ctx, argv, nil)
		if err != nil {
			err = fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
		}
		return out
	}
	sudo := func(argv ...string) []byte {
		if err != nil {
			return nil
		}
		var out []byte
		out, err = e.sudo(ctx, argv...)
		return out
	}
	raw.Ruleset = sudo("nft", "-s", "list", "ruleset")
	raw.Tables = sudo("nft", "list", "tables")
	raw.IPRule = run("ip", "rule")
	raw.Table52 = run("ip", "-j", "route", "show", "table", "52")
	version := run("env", "LC_ALL=C", "virsh", "-c", e.URI, "version")
	holds := run("apt-mark", "showhold")
	if err != nil {
		return s, raw, err
	}
	tables, err := tableLines(raw.Tables)
	if err != nil {
		return s, raw, err
	}
	s.TableCount = len(tables)
	s.TablesSHA256, s.RulesetSHA256 = hexSHA256(raw.Tables), hexSHA256(raw.Ruleset)
	s.IPRuleSHA256, s.Table52SHA256 = hexSHA256(raw.IPRule), hexSHA256(raw.Table52)
	if s.Libvirt, s.QEMU, err = parseVirshVersion(string(version)); err != nil {
		return s, raw, err
	}
	s.AptHolds = strings.Fields(string(holds))
	if phase == prereqPhase {
		in, err := gatherEtc(ctx, e, Baseline{})
		if err != nil {
			return s, raw, err
		}
		raw.EtcBaseline, err = json.MarshalIndent(etcBaseline{AppArmor: in.AppArmorFiles, Qemu: in.QemuFiles}, "", "  ")
		if err != nil {
			return s, raw, err
		}
	}
	return s, raw, nil
}

// parseVirshVersion returns the libvirt and QEMU versions virsh version
// prints in the C locale.
func parseVirshVersion(out string) (libvirt, qemu string, err error) {
	for l := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Using library: libvirt "); ok {
			libvirt = v
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Running hypervisor: QEMU "); ok {
			qemu = v
		}
	}
	if libvirt == "" || qemu == "" {
		return "", "", fmt.Errorf("virsh version printed no libvirt and QEMU version: %q", out)
	}
	return libvirt, qemu, nil
}
