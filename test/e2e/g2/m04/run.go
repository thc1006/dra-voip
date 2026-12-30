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
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// AddPlan returns the plan that gives record name of eos one block more,
// g1.NextBlock's. With public, the block has that address and media ports
// from its port on.
func AddPlan(eos []v1alpha1.EndpointOwnership, name string, public netip.AddrPort) (plan.Output, error) {
	i := slices.IndexFunc(eos, func(eo v1alpha1.EndpointOwnership) bool { return eo.Name == name })
	if i < 0 || len(eos[i].Spec.Owners) == 0 {
		return plan.Output{}, fmt.Errorf("no owned EndpointOwnership %s", name)
	}
	eo := eos[i]
	last := eo
	if n := len(eo.Spec.Blocks); public.IsValid() && n > 0 {
		// The next block's ports follow the last one's.
		last.Spec.Blocks = slices.Clone(eo.Spec.Blocks)
		b, first := &last.Spec.Blocks[n-1], int64(public.Port())
		b.AdvertisedIP, b.MediaFirst, b.MediaLast = public.Addr().String(), first-(b.MediaLast-b.MediaFirst+1), first-1
	}
	next, err := g1.NextBlock(last, eos)
	return plan.Output{APIVersion: "plan.dra.voip/v1alpha1", Kind: "Plan", Records: []plan.OutputRecord{{Name: eo.Name,
		NodeName: eo.Spec.Owners[len(eo.Spec.Owners)-1].NodeName, Realm: eo.Spec.Realm, LocalIP: eo.Spec.LocalIP,
		IPFamily: eo.Spec.IPFamily, Blocks: append(slices.Clone(eo.Spec.Blocks), next)}}}, err
}

// Judge judges the run in dir: its precondition and every check, as
// Verdict combines them. A file that it cannot read voids the checks that
// need it, and one that all need voids the run. With a stopped.json it
// judges the stop and, once the addition has started, the checks that need
// no new call. If the driver ended call A at the stop, they judge what A
// shows before that. The guard lines and 403 replies in Kamailio's log fail
// any run.
func Judge(dir string) (Result, []string) {
	guarded, stop := Check{"m04-guards", guards(dir)}, readStop(dir)
	r, err := Read(dir)
	block1, berr := g2.BlockOf(r.Inventory, r.Relay)
	// The target is the block whose record gets block 2: block 1, or
	// relay-2's in WorkerB.
	target, terr := g2.BlockOf(r.Inventory, r.Holder)
	if err := errors.Join(err, berr, terr); err != nil {
		if stop != nil {
			return Verdict(nil, []Check{guarded, {"m04-stopped", stop.judge(dir)}})
		}
		return Verdict(nil, []Check{guarded, {"setup", void(err)}})
	}
	var after v1alpha1.EndpointOwnershipList
	aerr := g2.ReadJSON(dir, "after/endpointownerships.json", &after)
	block2 := nextOf(after.Items, target.Name)
	av, ok := r.Available(block2.Name)
	var available error
	if !ok || block2.Name == "" {
		available = fmt.Errorf("no block after %s in its record became Available after add-block", target.Name)
	}
	samples, serr := readWith(ReadSamples, dir, "samples.jsonl")
	// Without av, or in a run that stopped, the items are judged as far as
	// the samples go.
	avErr, until := errors.Join(r.EventsErr, aerr), av
	lost := r.eventsLost()
	if avErr == nil && block2.Name != "" && !ok {
		avErr = lost
	}
	if n := len(samples); n > 0 && (avErr != nil || stop != nil) {
		if last := unix(samples[n-1].At).Add(-Margin); !ok || last.Before(av) {
			until = last
		}
	}

	var relay3 v1alpha1.RelayEpoch
	r3err := g2.ReadJSON(dir, "relayepoch-3.json", &relay3)
	bqs, bqErr := g2.ReadQuarantines(dir)
	var before, now resourceapi.ResourceSliceList
	sliceErr := errors.Join(g2.ReadJSON(dir, "before/resourceslices.json", &before), g2.ReadJSON(dir, "after/resourceslices.json", &now))
	watch, werr := readWith(ReadWatch, dir, "eo-watch.jsonl")
	counts, cntErr := readWith(g2.ReadCounts, dir, "counts.txt")
	holderLog, _ := os.ReadFile(filepath.Join(dir, "summary", "node-"+r.Holder.Spec.Node+".log")) // NotHeld voids an empty log
	j3, j3Cut := g2.WholeJournal(filepath.Join(dir, "ng-relay-3.journal"))
	// Without one of them Up fails.
	callerA, _ := os.ReadFile(filepath.Join(dir, "call-a", CallA.Caller, "out", "pjsua.log"))
	calleeA, _ := os.ReadFile(filepath.Join(dir, "call-a", CallA.Callee, "out", "pjsua.log"))
	calls, lostCall := newCalls(dir)

	kept, served := []string{block1.Name}, []Served{{r.Journal, r.Cut, block1}}
	callA := g0runExit(filepath.Join(dir, "call-a"))
	// g2_call writes call-a.exit, unless the driver ended call A at the
	// stop, after its last sample.
	_, xerr := os.Stat(filepath.Join(dir, "call-a.exit"))
	killed := stop != nil && xerr != nil
	var last time.Time
	if n := len(samples); killed && n > 0 {
		last = unix(samples[n-1].At).Add(-g2.HostsApart)
	}
	byeA, byeB := callerA, calleeA
	if killed {
		byeA, byeB = g2.Before(callerA, r.Add, last), g2.Before(calleeA, r.Add, last)
	}
	upUntil, mediaUntil := r.upUntil(last), r.mediaUntil(last)
	placed, up, pre := r.Placed(), r.Up(av), r.Precondition(av)
	// The media is judged through the step, or as far as a call A that the
	// driver ended was up.
	step, stepErr, gapsUntil, countsUntil := errors.Join(placed, up), avErr, time.Time{}, av.Add(10*time.Second)
	if killed {
		step, stepErr, gapsUntil = placed, nil, mediaUntil
		if !mediaUntil.After(r.Add) {
			step = errors.New("call A was not up after the addition")
		}
		if !ok || mediaUntil.Before(countsUntil) {
			countsUntil = mediaUntil
		}
	}
	if up == nil && ok {
		upUntil = time.Unix(1<<40, 0) // whatever time the witness gives
	}
	if r.Variant == WorkerB {
		upUntil = time.Time{} // call A is not on relay-2's set
		kept, served = append(kept, target.Name), append(served, Served{r.HolderJournal, r.HolderCut, target})
	}
	// Without av a round held back counts until call A or the run ended.
	held := av
	if !ok {
		held = slices.MaxFunc([]time.Time{until, r.upUntil(time.Time{}), stop.at()}, time.Time.Compare)
	}
	checks := []Check{
		guarded,
		{"m04-purpose", r.known()},
		check("m04-witness", placed, aerr, func() error {
			return cmp.Or(Witness(watch, target.KamailioSetID, block2.KamailioSetID, r.Holder.Spec.ClaimUID, r.Holder.Spec.Epoch, upUntil), void(werr))
		}),
		check("m04-not-held", placed, nil, func() error {
			return cmp.Or(NotHeld(holderLog, r.Add, held, target.Name, block2.Name, target.KamailioSetID, bqs), void(errors.Join(bqErr, cmp.Or(avErr, lost))))
		}),
		check("m04-available", placed, errors.Join(aerr, sliceErr), func() error { return Gained(before.Items, now.Items, block2.Name, kept...) }),
		check("m04-kept", placed, nil, func() error {
			return cmp.Or(Kept(samples, r.Add, until, block1.Name, r.Relay.Spec.ClaimUID), void(serr), callA)
		}),
	}
	if r.Variant == WorkerB {
		checks = append(checks, check("m04-other-record", placed, aerr, func() error {
			return cmp.Or(Untouched(watch, recordOf(r.Inventory, block1.Name), block2.KamailioSetID), void(werr))
		}), check("m04-other-record", placed, nil, func() error { return cmp.Or(Quarantined(bqs, block1.Name), void(bqErr)) }))
	}
	checks = append(checks, []Check{
		{"m04-carried", r.Carried(up == nil)},
		{"m04-dropped", g2.Dropped(byeA, byeB, r.Add)},
		check("m04-sdp", placed, nil, func() error { return cmp.Or(Unmoved(callerA, calleeA, r.Add, up == nil), callA) }),
		check("m04-media", step, nil, func() error {
			if !r.listens() {
				return callA
			}
			return cmp.Or(r.Steady(gapsUntil), callA)
		}),
		check("m04-media", step, stepErr, func() error { return cmp.Or(Counted(counts, r.Add, countsUntil), void(cntErr)) }),
	}...)
	if stop != nil {
		return Verdict(placed, append([]Check{{"m04-stopped", stop.judge(dir)}}, checks...))
	}
	checks = append(checks,
		Check{"m04-journal", void(errors.Join(r.Cut, r.HolderCut, j3Cut))},
		Check{"m04-cfg-reads", cfgReads(dir)},
		check("m04-available", placed, avErr, func() error { return available }),
		check("m04-relay-3", placed, nil, func() error { return tookOffers(dir, j3) }),
		check("m04-new-call", placed, nil, func() error {
			return cmp.Or(NewCall(calls, r.listens(), relay3, errors.Join(r3err, aerr), Served{j3, j3Cut, block2}, served...), lostCall, unkept(dir, calls, append(served, Served{Journal: j3})))
		}))
	if r.Oracle {
		rec, err := g2.KamailioRecord(dir)
		// Without av a call A that ended early cannot be told from a bad one.
		checks = append(checks, Check{"m04-g2-record", void(err)},
			check("m04-oracle call-a", r.outside(callerA, av), avErr, func() error { return r.Judged("call-a", rec) }))
		for _, c := range calls {
			name := filepath.Base(c)
			checks = append(checks, check("m04-oracle "+name, placed, nil, func() error { return r.Judged(name, rec) }))
		}
	}
	return Verdict(pre, checks)
}

// newCalls returns the directories of the calls N in dir, in order, and
// ErrVoid when one after the first has no call before it: the drivers count
// them from 1.
func newCalls(dir string) ([]string, error) {
	calls, _ := filepath.Glob(filepath.Join(dir, "call-n*"))
	// The lab's g2_call writes call-nK.exit, .log and -*.json beside each call.
	calls = slices.DeleteFunc(calls, func(p string) bool { fi, err := os.Stat(p); return err != nil || !fi.IsDir() })
	// A g0run that stops early may leave only its .exit and .log.
	for _, ext := range []string{".exit", ".log"} {
		files, _ := filepath.Glob(filepath.Join(dir, "call-n*"+ext))
		for _, p := range files {
			if p = strings.TrimSuffix(p, ext); !slices.Contains(calls, p) {
				calls = append(calls, p)
			}
		}
	}
	slices.Sort(calls)
	for _, p := range calls {
		n, _ := strconv.Atoi(strings.TrimPrefix(filepath.Base(p), "call-n"))
		if before := fmt.Sprintf("call-n%d", n-1); n > 1 && !slices.Contains(calls, filepath.Join(dir, before)) {
			return calls, fmt.Errorf("%s has no %s before it: %w", filepath.Base(p), before, ErrVoid)
		}
	}
	return calls, nil
}

// unkept returns ErrVoid when a journal of served has a call other than call
// A, those of calls and the load's: the files of a call N are gone then.
func unkept(dir string, calls []string, served []Served) error {
	var kept []string
	for _, d := range append([]string{filepath.Join(dir, "call-a")}, calls...) {
		c := callOf(d)
		caller, _ := os.ReadFile(filepath.Join(d, c.Caller, "out", "pjsua.log"))
		callee, _ := os.ReadFile(filepath.Join(d, c.Callee, "out", "pjsua.log"))
		sides, _ := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
		kept = append(kept, sides.CallID)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "load", "prefix.txt"))
	load := string(bytes.TrimSpace(b))
	for _, s := range served {
		for _, r := range s.Journal {
			if id := r.CallID; id != "" && !slices.Contains(kept, id) && (load == "" || !strings.HasPrefix(id, load)) {
				return fmt.Errorf("a relay's journal has call %s, of which no call's files are left: %w", id, ErrVoid)
			}
		}
	}
	return nil
}

// readWith reads file name in dir with parse, but for a last line without
// its newline, which its writer did not finish.
func readWith[T any](parse func([]byte) ([]T, error), dir, name string) ([]T, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	return parse(b[:bytes.LastIndexByte(b, '\n')+1])
}

// cfgReads returns ErrVoid when dir has a run.json, which only the lab
// writes, but not each setting of g2.cfg in its cfg-reads.json.
func cfgReads(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, "run.json")); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return void(g2.CheckCfgReads(dir))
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
