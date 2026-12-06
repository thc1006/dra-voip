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
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// Baseline is what the residue check compares the host with. Tables,
// AppArmor and Qemu are from before the build; FirstAppArmor, the first
// SHA-256 of each lab VM's profile, outlives builds. NoBuild means there
// is no build to compare with; BuildID may still name one that teardown
// adopted, which the results are filed under.
type Baseline struct {
	NoBuild        bool
	BuildID        string
	Tables         []string
	AppArmor, Qemu map[string]string
	FirstAppArmor  map[string]string
}

// GatherResidue reads what lab teardown may have left on the host and
// judges it with lab.CheckNFTResidue. Only lab names count; other tables
// are noted. A failed query is an error, not a clean host.
func GatherResidue(ctx context.Context, e Env, base Baseline) (lab.Residue, error) {
	in, err := gatherNFT(ctx, e, base)
	if err != nil {
		return lab.Residue{}, fmt.Errorf("residue: %w", err)
	}
	r := lab.CheckNFTResidue(in)
	if base.NoBuild {
		r.Notes = append(r.Notes, "no lab build to compare with, so only lab names were judged")
	}
	return r, nil
}

func gatherNFT(ctx context.Context, e Env, base Baseline) (lab.NFTResidueInput, error) {
	out, err := e.sudo(ctx, "nft", "list", "tables")
	if err != nil {
		return lab.NFTResidueInput{}, err
	}
	in := lab.NFTResidueInput{Tables: strings.Split(string(out), "\n"), BaselineTables: base.Tables,
		LibvirtTables: map[string][]byte{}, LabCIDRs: []netip.Prefix{e.Lab.MediaPrefix, e.Lab.MgmtPrefix}}
	for _, fam := range []string{"ip", "ip6"} {
		if !slices.Contains(in.Tables, "table "+fam+" libvirt_network") {
			continue
		}
		if in.LibvirtTables[fam], err = e.sudo(ctx, "nft", "-s", "list", "table", fam, "libvirt_network"); err != nil {
			return lab.NFTResidueInput{}, err
		}
	}
	if in.ActiveNetworks, err = e.virshList(ctx, "net-list", "--name"); err != nil {
		return lab.NFTResidueInput{}, err
	}
	for _, save := range []struct {
		cmd string
		dst *string
	}{{"iptables-save", &in.IPTablesSave}, {"ip6tables-save", &in.IP6TablesSave}} {
		out, err := e.sudo(ctx, save.cmd)
		if err != nil {
			return lab.NFTResidueInput{}, err
		}
		*save.dst = string(out)
	}
	tmpl, err := labfiles.EmptyLibvirtTable()
	if err != nil {
		return lab.NFTResidueInput{}, err
	}
	in.Template = string(tmpl)
	in.LabNames = []string{lab.MgmtBridge, lab.MediaBridge}
	for _, vm := range e.Lab.Names() {
		in.LabNames = append(in.LabNames, lab.MgmtTap(vm), lab.MediaTap(vm))
	}
	return in, nil
}

// loadBaseline reads the baseline of build a from its host directory, or
// of no build when a is nil.
func loadBaseline(stateDir string, a *Attempt) (Baseline, error) {
	b := Baseline{NoBuild: a == nil}
	if a == nil {
		return b, nil
	}
	b.BuildID = a.StateFile.BuildID
	out, err := os.ReadFile(filepath.Join(a.dir(), "host", "tables-before-prereq.txt"))
	if err == nil {
		b.Tables, err = tableLines(out)
	}
	if err != nil {
		return Baseline{}, unknown("baseline of lab build %s: %v", b.BuildID, err)
	}
	return b, nil
}
