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

package m04

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// AddPlan returns the plan that gives record name of eos one block more,
// g1.NextBlock's.
func AddPlan(eos []v1alpha1.EndpointOwnership, name string) (plan.Output, error) {
	i := slices.IndexFunc(eos, func(eo v1alpha1.EndpointOwnership) bool { return eo.Name == name })
	if i < 0 || len(eos[i].Spec.Owners) == 0 {
		return plan.Output{}, fmt.Errorf("no owned EndpointOwnership %s", name)
	}
	eo := eos[i]
	next, err := g1.NextBlock(eo, eos)
	return plan.Output{APIVersion: "plan.dra.voip/v1alpha1", Kind: "Plan", Records: []plan.OutputRecord{{Name: eo.Name,
		NodeName: eo.Spec.Owners[len(eo.Spec.Owners)-1].NodeName, Realm: eo.Spec.Realm, LocalIP: eo.Spec.LocalIP,
		IPFamily: eo.Spec.IPFamily, Blocks: append(slices.Clone(eo.Spec.Blocks), next)}}}, err
}

// Judge judges the run in dir: its precondition and every check, as
// Verdict combines them. A file it cannot read makes the run INVALID, but
// a relay's journal only voids m04-journal and what needs its records. The
// guard lines and 403 replies in Kamailio's log fail any run.
func Judge(dir string) (Result, []string) {
	r, err := Read(dir)
	var after v1alpha1.EndpointOwnershipList
	var relay3 v1alpha1.RelayEpoch
	var bqs v1alpha1.BlockQuarantineList
	var before, now resourceapi.ResourceSliceList
	err = errors.Join(err, g2.ReadJSON(dir, "after/endpointownerships.json", &after), g2.ReadJSON(dir, "relayepoch-3.json", &relay3),
		g2.ReadJSON(dir, "blockquarantines.json", &bqs), g2.ReadJSON(dir, "before/resourceslices.json", &before),
		g2.ReadJSON(dir, "after/resourceslices.json", &now))
	file := func(name string) []byte {
		b, ferr := os.ReadFile(filepath.Join(dir, name))
		err = errors.Join(err, ferr)
		return b
	}
	watch, werr := ReadWatch(file("eo-watch.jsonl"))
	samples, serr := ReadSamples(file("samples.jsonl"))
	counts, cerr := g2.ReadCounts(file("counts.txt"))
	holderLog := file(filepath.Join("summary", "node-"+r.Holder.Spec.Node+".log"))
	callerA, calleeA := file("call-a/"+CallA.Caller+"/out/pjsua.log"), file("call-a/"+CallA.Callee+"/out/pjsua.log")
	j3, j3Cut := g2.WholeJournal(filepath.Join(dir, "ng-relay-3.journal"))
	block1, berr := g2.BlockOf(r.Inventory, r.Relay)
	calls, _ := filepath.Glob(filepath.Join(dir, "call-n*"))
	// The lab's g2_call writes call-nK.exit, .log and -*.json beside each call.
	calls = slices.DeleteFunc(calls, func(p string) bool { fi, err := os.Stat(p); return err != nil || !fi.IsDir() })
	// A g0run that stops early may leave only its .exit.
	exits, _ := filepath.Glob(filepath.Join(dir, "call-n*.exit"))
	for _, p := range exits {
		if p = strings.TrimSuffix(p, ".exit"); !slices.Contains(calls, p) {
			calls = append(calls, p)
		}
	}
	slices.Sort(calls)
	guarded := Check{"m04-guards", guards(dir)}
	setup := func(err error) (Result, []string) {
		return Verdict(nil, []Check{guarded, {"setup", fmt.Errorf("%w: %w", err, ErrVoid)}})
	}
	if err := errors.Join(err, werr, serr, cerr, berr); err != nil {
		return setup(err)
	}
	// The target is the block whose record gets block 2: block 1, or
	// relay-2's in WorkerB.
	target, terr := g2.BlockOf(r.Inventory, r.Holder)
	if terr != nil {
		return setup(terr)
	}
	block2 := nextOf(after.Items, target.Name)
	av, ok := r.Available(block2.Name)
	var available error
	if !ok || block2.Name == "" {
		available = fmt.Errorf("no block after %s in its record became Available after add-block", target.Name)
	}
	kept, served := []string{block1.Name}, []Served{{r.Journal, r.Cut, block1}}
	callA := g0runExit(filepath.Join(dir, "call-a"))
	if r.Variant == WorkerB {
		kept, served = append(kept, target.Name), append(served, Served{r.HolderJournal, r.HolderCut, target})
	}
	cut := errors.Join(r.Cut, r.HolderCut, j3Cut)
	if cut != nil {
		cut = fmt.Errorf("%w: %w", cut, ErrVoid)
	}
	placed, up, pre := r.Placed(), r.Up(av), r.Precondition(av)
	// given returns a check's err, or nil when pre, which alone can explain it, failed.
	given := func(pre, err error) error {
		if pre != nil {
			return nil
		}
		return err
	}
	checks := []Check{
		guarded,
		{"m04-purpose", r.known()},
		{"m04-journal", cut},
		{"m04-witness", given(placed, Witness(watch, target.KamailioSetID, block2.KamailioSetID, r.Holder.Spec.ClaimUID, r.Holder.Spec.Epoch, r.Variant != WorkerB && up == nil))},
		{"m04-not-held", given(placed, NotHeld(holderLog, r.Add, av, target.Name, block2.Name, target.KamailioSetID, bqs.Items))},
		{"m04-available", given(placed, errors.Join(available, Gained(before.Items, now.Items, block2.Name, kept...)))},
		{"m04-new-call", given(placed, NewCall(calls, r.hears, relay3, Served{j3, j3Cut, block2}, served...))},
		{"m04-carried", r.Carried(up == nil)},
		{"m04-dropped", g2.Dropped(callerA, calleeA, r.Add)},
		{"m04-kept", given(placed, cmp.Or(Kept(samples, r.Add, av, block1.Name, r.Relay.Spec.ClaimUID), callA))},
		{"m04-sdp", given(placed, cmp.Or(Unmoved(callerA, calleeA, r.Add, up == nil), callA))},
		{"m04-media", given(pre, cmp.Or(r.Media(counts, av), callA))},
	}
	if r.Variant == WorkerB {
		checks = append(checks, Check{"m04-other-record", given(placed, errors.Join(Untouched(watch, recordOf(r.Inventory, block1.Name), block2.KamailioSetID),
			Quarantined(bqs.Items, block1.Name)))})
	}
	if r.Oracle {
		rec, err := g2.KamailioRecord(dir)
		if err != nil {
			err = fmt.Errorf("%w: %w", err, ErrVoid)
		}
		checks = append(checks, Check{"m04-g2-record", err}, Check{"m04-oracle call-a", given(r.outside(callerA, av), r.Judged("call-a", rec))})
		for _, c := range calls {
			name := filepath.Base(c)
			checks = append(checks, Check{"m04-oracle " + name, given(placed, r.Judged(name, rec))})
		}
	}
	return Verdict(pre, checks)
}

// nextOf returns the block after block1 in its record of eos when it is
// the record's last, or no block.
func nextOf(eos []v1alpha1.EndpointOwnership, block1 string) v1alpha1.BlockEntry {
	var next v1alpha1.BlockEntry
	for _, eo := range eos {
		if i := slices.IndexFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == block1 }); i >= 0 && len(eo.Spec.Blocks) == i+2 {
			next = eo.Spec.Blocks[i+1]
		}
	}
	return next
}

// recordOf returns the name of the record in eos that holds block.
func recordOf(eos []v1alpha1.EndpointOwnership, block string) string {
	for _, eo := range eos {
		if slices.ContainsFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == block }) {
			return eo.Name
		}
	}
	return ""
}
