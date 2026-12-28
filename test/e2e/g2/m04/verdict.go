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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// CallN is a new call placed after block 2 became Available.
var CallN = g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 15 * time.Second}

// callOf returns the call in dir, a call N: CallN, or in the lab, where
// ua-a calls ua-b again after call A, the same call between A's UAs.
func callOf(dir string) g0a.Call {
	if _, err := os.Stat(filepath.Join(dir, CallN.Caller)); err != nil {
		return g0a.Call{Caller: CallA.Caller, Callee: CallA.Callee, Duration: CallN.Duration}
	}
	return CallN
}

// g0runExit returns ErrVoid unless dir.exit, which the lab's g2_call
// writes beside call dir, says that g0run exited 0; otherwise g0run found
// its own run of the call wanting, as in its clock or evidence part.
// Without the file it returns nil, as on kind, unless the lab's dir.log
// is there.
func g0runExit(dir string) error {
	b, err := os.ReadFile(dir + ".exit")
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(dir + ".log"); err == nil {
			return fmt.Errorf("%s: no exit status of g0run: %w", filepath.Base(dir), ErrVoid)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", err, ErrVoid)
	}
	if s := strings.TrimSpace(string(b)); s != "0" {
		return fmt.Errorf("%s: g0run exited %s: %w", filepath.Base(dir), s, ErrVoid)
	}
	return nil
}

// notStarted returns why the call in dir lacks a UA log: a failure when
// the ControlTerm's admission is not Open, a relay's Pod is gone or a
// container has not started though it has its image, else exit, an ErrVoid,
// with g0run's reasons or the missing files.
func notStarted(dir string, exit error) error {
	var terms v1alpha1.ControlTermList
	var v lab.FinalVerdict
	var why []string
	if err := g2.ReadJSON(filepath.Dir(dir), filepath.Base(dir)+"-controlterms.json", &terms); err != nil {
		why = append(why, err.Error())
	} else if len(terms.Items) != 1 || terms.Items[0].Status.Admission != "Open" {
		var got []string
		for _, t := range terms.Items {
			got = append(got, t.Name+" "+t.Status.Admission)
		}
		return fmt.Errorf("not placed: the ControlTerms' admission after it is %q, want one Open", got)
	}
	if err := g2.ReadJSON(dir, "lab/verdict.json", &v); err != nil {
		why = append(why, err.Error())
	}
	for _, p := range v.Parts {
		for _, r := range p.Reasons {
			// The texts of startWorkload, runPods and JoinCRI in test/media/g0b.
			_, waiting, notStarted := strings.Cut(r, "has no container ID yet")
			if strings.Contains(r, "has admission") || strings.Contains(r, "no Pod of relay") || notStarted && !imageLacks(waiting) {
				return errors.New("not placed: " + r)
			}
			why = append(why, r)
		}
	}
	return fmt.Errorf("UA logs missing: %s: %w", strings.Join(why, "; "), exit)
}

// imageLacks reports whether kubelet's reason for a waiting container is
// about its image. The driver imports the images, so that is the lab's.
func imageLacks(reason string) bool { return strings.Contains(reason, "Image") }

// Result is a run's verdict.
type Result string

// The results of docs/acceptance.md.
const (
	Pass    Result = "PASS"
	Fail    Result = "FAIL"
	Invalid Result = "INVALID"
)

// Check is one of the case's checks and what it found.
type Check struct {
	Name string
	Err  error
}

// check returns name's check as judge finds it. It has nothing to say when
// pre, which alone can explain a failure, failed, and is void when the
// files it needs could not be read, for err.
func check(name string, pre, err error, judge func() error) Check {
	switch {
	case pre != nil:
		return Check{Name: name}
	case err != nil:
		return Check{name, void(err)}
	}
	return Check{name, judge()}
}

// void returns err as an ErrVoid, or nil for nil.
func void(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", err, ErrVoid)
}

// Verdict returns the result of a run and why: FAIL when a check failed,
// else INVALID when pre, the precondition, failed or a check was void,
// else PASS. Judge leaves out a check whose failure pre could explain.
func Verdict(pre error, checks []Check) (Result, []string) {
	var fails, voids, why []string
	for _, c := range checks {
		switch {
		case errors.Is(c.Err, ErrVoid):
			voids = append(voids, c.Name+": "+c.Err.Error())
		case c.Err != nil:
			fails = append(fails, c.Name+": "+c.Err.Error())
		}
	}
	if pre != nil {
		why = []string{"m04-precondition: " + pre.Error()}
	}
	switch {
	case len(fails) > 0:
		return Fail, slices.Concat(fails, voids, why)
	case pre != nil || len(voids) > 0:
		return Invalid, append(why, voids...)
	}
	return Pass, nil
}

// Served is a relay's block, with that relay's gate journal.
type Served struct {
	Journal []journal.Record
	Cut     error // why Journal is not whole
	Block   v1alpha1.BlockEntry
}

// NewCall returns an error unless relay-3, Registrable on on3's block, block
// 2, carried the first of calls, the directories of the calls N in order,
// whose offer on3's journal has, both SDPs in block 2 and both sides heard,
// by hears. A call before it must be on a served block, by its journal, and
// pass the same there. No call on block2 is ErrVoid, as is, when no call
// fails, a call whose g0run did not exit 0. Such a call that lacks a UA log
// fails when the other log shows a refusal or notStarted finds a failure. A
// call in no journal is ErrVoid if both sides heard and the journal of the
// block with its SDPs was not read to its end.
func NewCall(calls []string, hears func(string, g0a.Call) error, relay3 v1alpha1.RelayEpoch, on3 Served, served ...Served) error {
	block2 := on3.Block
	if relay3.Spec.Block != block2.Name || relay3.Status.Node.Phase != "Registrable" {
		return fmt.Errorf("relay-3's RelayEpoch is on block %s and %q, want %s and Registrable", relay3.Spec.Block, relay3.Status.Node.Phase, block2.Name)
	}
	var void error
	for _, dir := range calls {
		c := callOf(dir)
		caller, cerr := os.ReadFile(filepath.Join(dir, c.Caller, "out", "pjsua.log"))
		callee, eerr := os.ReadFile(filepath.Join(dir, c.Callee, "out", "pjsua.log"))
		if err := errors.Join(cerr, eerr); err != nil {
			exit := g0runExit(dir)
			if exit == nil {
				return err
			}
			err := cmp.Or(g2.Refused(caller), g2.Refused(callee), notStarted(dir, exit))
			if !errors.Is(err, ErrVoid) {
				return fmt.Errorf("%s: %w", filepath.Base(dir), err)
			}
			void = cmp.Or(void, err)
			continue
		}
		sides, err := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(dir), err)
		}
		b, last := block2, true
		if g2.OfferedUnsealed(on3.Journal, sides.CallID) != nil {
			i := slices.IndexFunc(served, func(s Served) bool { return g2.OfferedUnsealed(s.Journal, sides.CallID) == nil })
			if i < 0 {
				lost := slices.ContainsFunc(append([]Served{on3}, served...), func(s Served) bool {
					return !g2.ReadToEnd(s.Journal, s.Cut) && g2.InBlock(c.Caller, sides.Caller, s.Block) == nil && g2.InBlock(c.Callee, sides.Callee, s.Block) == nil
				})
				if !lost {
					return fmt.Errorf("%s: no relay's journal has the offer of call %s", filepath.Base(dir), sides.CallID)
				}
				if err := hears(dir, c); err != nil {
					return err
				}
				void = cmp.Or(void, fmt.Errorf("%s: the journal read has no offer of call %s: %w", filepath.Base(dir), sides.CallID, ErrVoid))
				continue
			}
			b, last = served[i].Block, false
		}
		err = errors.Join(g2.InBlock(c.Caller, sides.Caller, b), g2.InBlock(c.Callee, sides.Callee, b),
			hears(dir, c))
		if err != nil {
			return err
		}
		if last {
			return cmp.Or(g0runExit(dir), void)
		}
		void = cmp.Or(void, g0runExit(dir))
	}
	return cmp.Or(void, fmt.Errorf("none of %d new calls went to block 2: %w", len(calls), ErrVoid))
}

// Counted returns an error unless block 1's counts rose at 75 packets a
// second or more from Margin before add to 10 s after av. Counts that rose
// but do not cover that time are ErrVoid.
func Counted(counts []g2.Count, add, av time.Time) error {
	from, to := add.Add(-Margin), av.Add(10*time.Second)
	if len(counts) == 0 {
		return fmt.Errorf("counts.txt has no counts: %w", ErrVoid)
	}
	first, last := counts[0].At, counts[len(counts)-1].At
	start, end := slices.MaxFunc([]time.Time{from, first}, time.Time.Compare), slices.MinFunc([]time.Time{to, last}, time.Time.Compare)
	if err := g2.CountedIn(counts, start, end); err != nil {
		return err
	}
	if first.After(from) || last.Before(to) {
		return fmt.Errorf("the counts go from %s to %s, want %s to %s: %w", clock(first), clock(last), clock(from), clock(to), ErrVoid)
	}
	return nil
}
