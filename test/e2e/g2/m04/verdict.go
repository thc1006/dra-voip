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
	"github.com/thc1006/dra-voip/test/media/topology"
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
// Without the file it returns nil, as on kind, unless the lab's dir.log or
// its run.json is there.
func g0runExit(dir string) error {
	b, err := os.ReadFile(dir + ".exit")
	if errors.Is(err, fs.ErrNotExist) {
		for _, name := range []string{dir + ".log", filepath.Join(filepath.Dir(dir), "run.json")} {
			if _, err := os.Stat(name); err == nil {
				return fmt.Errorf("%s: no exit status of g0run: %w", filepath.Base(dir), ErrVoid)
			}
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

// NewCall returns an error unless relay-3, Registrable on the block of on3,
// carried one of calls, the directories of the calls N in order, by on3's
// journal, and each of calls passes newCall. No call on relay-3 is ErrVoid,
// as is, when no call fails, a void one or lost, why relay-3's RelayEpoch or
// its block could not be read.
func NewCall(calls []string, listens bool, relay3 v1alpha1.RelayEpoch, lost error, on3 Served, served ...Served) error {
	if n := relay3.Status.Node; lost == nil && (relay3.Spec.Block != on3.Block.Name || n.Phase != "Registrable") {
		return fmt.Errorf("relay-3's RelayEpoch is on block %s and %q, want %s and Registrable", relay3.Spec.Block, n.Phase, on3.Block.Name)
	}
	why, reached := void(lost), false
	for _, dir := range calls {
		on, err := newCall(dir, listens, lost, append([]Served{on3}, served...))
		if err != nil {
			err = fmt.Errorf("%s: %w", filepath.Base(dir), err)
		}
		if err != nil && !errors.Is(err, ErrVoid) {
			return err
		}
		why = cmp.Or(why, err, g0runExit(dir))
		reached = reached || on == 0
	}
	if reached {
		return why
	}
	return cmp.Or(why, fmt.Errorf("none of %d new calls went to block 2: %w", len(calls), ErrVoid))
}

// newCall returns which of served carried the call in dir, by their
// journals, or -1, and an error unless its logs and recordings show it
// answered and, if listens, heard both ways, one of served took its offer,
// and its audio is in that block. A log or a recording that is missing or
// cut, a faint own tone, a journal that may have lost the offer, and a first
// block that is not known, for lost, make it ErrVoid when nothing else fails.
func newCall(dir string, listens bool, lost error, served []Served) (int, error) {
	c := callOf(dir)
	caller, cerr := os.ReadFile(filepath.Join(dir, c.Caller, "out", "pjsua.log"))
	callee, eerr := os.ReadFile(filepath.Join(dir, c.Callee, "out", "pjsua.log"))
	sides, serr := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	var fails, voids []error
	add := func(err error, sure bool) {
		if sure && !errors.Is(err, ErrVoid) {
			fails = append(fails, err)
		} else {
			voids = append(voids, void(err))
		}
	}
	whole := wholeLog(caller) && wholeLog(callee)
	if err := errors.Join(cerr, eerr); err != nil {
		add(cmp.Or(g2.Refused(caller), g2.Refused(callee), notStarted(dir, cmp.Or(g0runExit(dir), void(err)))), true)
	} else if serr != nil {
		refused := cmp.Or(g2.Refused(caller), g2.Refused(callee))
		add(cmp.Or(refused, serr), whole || refused != nil)
	} else if !whole {
		add(errors.New("a UA's log ends before pjsua did"), false)
	}
	for _, p := range [][2]string{{c.Caller, c.Callee}, {c.Callee, c.Caller}} {
		if err := g2.HeardBy(dir, topology.G0a(), p[0], p[1], c.Duration); listens && err != nil {
			unsure := errors.Is(err, g2.ErrNoRecording) || errors.Is(err, g0a.ErrFaintOwnTone)
			add(err, errors.Is(err, g0a.ErrOwnTone) || whole && !unsure)
		}
	}
	in := func(b v1alpha1.BlockEntry) error {
		return errors.Join(g2.InBlock(c.Caller, sides.Caller, b), g2.InBlock(c.Callee, sides.Callee, b))
	}
	on := -1
	if serr == nil {
		on = slices.IndexFunc(served, func(s Served) bool { return g2.OfferedUnsealed(s.Journal, sides.CallID) == nil })
	}
	switch {
	case serr != nil:
	case on < 0:
		if slices.ContainsFunc(served, func(s Served) bool {
			return !g2.ReadToEnd(s.Journal, s.Cut) && (in(s.Block) == nil || s.Block.Name == "")
		}) {
			add(fmt.Errorf("the journal read has no offer of call %s", sides.CallID), false)
		} else {
			add(fmt.Errorf("no relay's journal has the offer of call %s", sides.CallID), true)
		}
	case on == 0 && lost != nil:
	default:
		add(in(served[on].Block), true)
	}
	return on, cmp.Or(errors.Join(fails...), errors.Join(voids...))
}

// wholeLog reports whether log goes on to pjsua's end.
func wholeLog(log []byte) bool {
	return bytes.HasSuffix(bytes.TrimSpace(log), []byte("PJSUA destroyed..."))
}

// Counted returns an error unless block 1's counts rose at 75 packets a
// second or more from Margin before add until to. Counts that rose but do
// not cover that time are ErrVoid.
func Counted(counts []g2.Count, add, to time.Time) error {
	from := add.Add(-Margin)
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
