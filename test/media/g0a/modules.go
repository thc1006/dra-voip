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
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var (
	// procModules lists the loaded kernel modules; a variable for tests.
	procModules = "/proc/modules"
	// libModules holds each kernel release's modules.builtin.
	libModules = "/lib/modules"
)

// checkModules stops the run, as not started, when a module that r.d.rules
// or ctevents need is not loaded. The record then has the tool versions too.
func (r *runner) checkModules(ctx context.Context) error {
	if len(r.d.rules) == 0 {
		return nil
	}
	need := ruleModules(r.d.rules...)
	if r.d.ctevents != "" {
		// The kernel would load it when ctevents joins its groups.
		need = append(need, "nf_conntrack_netlink")
	}
	why, err := MissingModules(need...)
	if err != nil || why == "" {
		return r.step("check kernel modules", err)
	}
	return r.notStarted(ctx, "check kernel modules", why)
}

// checkNetns stops the run, as not started, when r.d.cleanNetns asks for a
// netns that the reading before the capture found with ct rules or a nat
// chain. A reading that failed stops nothing here; the record says so.
func (r *runner) checkNetns(ctx context.Context) error {
	if !r.d.cleanNetns {
		return nil
	}
	st, err := ReadHostStateFile(filepath.Join(r.dir, HostStateFiles[0]))
	if err != nil || !st.Ruleset.CtRules && !st.Ruleset.NatChain {
		return nil
	}
	why := judge.PreconditionHostState.Reason("the netns has ct rules or a nat chain before the capture")
	return r.notStarted(ctx, "check host state", runjson.Reason(why))
}

// notStarted records that the run stops before its capture for why, with
// what its record still needs, and fails step.
func (r *runner) notStarted(ctx context.Context, step string, why runjson.Reason) error {
	cr := &r.rec.Setup.Capture
	var err error
	cr.Tcpdump, cr.Libpcap, err = tcpdumpVersions(ctx, r.rt)
	r.rec.NotStarted = []runjson.Reason{why}
	return r.step(step, errors.Join(errors.New(string(why)), err))
}

// CheckModules returns a precondition/kernel-module reason naming the
// modules rules need that are neither loaded nor built in, or "" if none.
// G0a never loads a module, and nft would.
func CheckModules(rules ...string) (runjson.Reason, error) {
	return MissingModules(ruleModules(rules...)...)
}

// ruleModules returns the modules rules need: nf_tables, nft_numgen for
// numgen, and conntrack and NAT for snat.
func ruleModules(rules ...string) []string {
	need := []string{"nf_tables"}
	if slices.ContainsFunc(rules, func(r string) bool { return strings.Contains(r, " numgen ") }) {
		need = append(need, "nft_numgen")
	}
	if slices.ContainsFunc(rules, func(r string) bool { return strings.Contains(r, " snat to ") }) {
		need = append(need, "nf_conntrack", "nf_nat", "nft_chain_nat", "nft_nat")
	}
	return need
}

// MissingModules returns a precondition/kernel-module reason naming the
// modules of need that are neither loaded nor built in, or "" if none.
func MissingModules(need ...string) (runjson.Reason, error) {
	b, err := os.ReadFile(procModules)
	if err != nil {
		return "", err
	}
	var have []string
	for l := range strings.Lines(string(b)) {
		name, _, _ := strings.Cut(l, " ")
		have = append(have, name)
	}
	release, err := os.ReadFile(osRelease)
	if err != nil {
		return "", err
	}
	// A missing file lists no built-in module.
	b, err = os.ReadFile(filepath.Join(libModules, strings.TrimSpace(string(release)), "modules.builtin"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for l := range strings.Lines(string(b)) {
		have = append(have, strings.TrimSuffix(path.Base(strings.TrimSpace(l)), ".ko"))
	}
	missing := slices.DeleteFunc(slices.Clone(need), func(m string) bool { return slices.Contains(have, m) })
	if len(missing) == 0 {
		return "", nil
	}
	return runjson.Reason(judge.PreconditionKernelModule.Reason(strings.Join(missing, " and ") + " not loaded")), nil
}
