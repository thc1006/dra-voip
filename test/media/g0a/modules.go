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
	"os"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// procModules lists the loaded kernel modules; a variable for tests.
var procModules = "/proc/modules"

// checkModules stops the run, as not started, when a module r.d.rules
// need is not loaded. The record then has the tool versions too.
func (r *runner) checkModules(ctx context.Context) error {
	if len(r.d.rules) == 0 {
		return nil
	}
	why, err := CheckModules(r.d.rules...)
	if err != nil || why == "" {
		return r.step("check kernel modules", err)
	}
	return r.notStarted(ctx, "check kernel modules", why)
}

// notStarted records that the run stops before its network for why, with
// what its record still needs, and fails step.
func (r *runner) notStarted(ctx context.Context, step string, why runjson.Reason) error {
	cr := &r.rec.Setup.Capture
	var err error
	cr.Tcpdump, cr.Libpcap, err = tcpdumpVersions(ctx, r.rt)
	r.rec.NotStarted = []runjson.Reason{why}
	return r.step(step, errors.Join(errors.New(string(why)), err))
}

// CheckModules returns a precondition/kernel-module reason naming the
// modules rules need that are not loaded, or "" if all are: nf_tables, and
// nft_numgen for numgen. G0a never loads a module, and nft would.
func CheckModules(rules ...string) (runjson.Reason, error) {
	need := []string{"nf_tables"}
	if slices.ContainsFunc(rules, func(r string) bool { return strings.Contains(r, " numgen ") }) {
		need = append(need, "nft_numgen")
	}
	b, err := os.ReadFile(procModules)
	if err != nil {
		return "", err
	}
	var loaded []string
	for l := range strings.Lines(string(b)) {
		name, _, _ := strings.Cut(l, " ")
		loaded = append(loaded, name)
	}
	missing := slices.DeleteFunc(need, func(m string) bool { return slices.Contains(loaded, m) })
	if len(missing) == 0 {
		return "", nil
	}
	return runjson.Reason(judge.PreconditionKernelModule.Reason(strings.Join(missing, " and ") + " not loaded")), nil
}
