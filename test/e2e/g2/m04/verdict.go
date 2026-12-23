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

// Verdict returns the result of a run and why: INVALID when pre, the
// precondition, failed, FAIL when a check failed, INVALID when a check
// was void and none failed, else PASS. A failure wins over a void.
func Verdict(pre error, checks []Check) (Result, []string) {
	if pre != nil {
		return Invalid, []string{"m04-precondition: " + pre.Error()}
	}
	var fails, voids []string
	for _, c := range checks {
		switch {
		case errors.Is(c.Err, ErrVoid):
			voids = append(voids, c.Name+": "+c.Err.Error())
		case c.Err != nil:
			fails = append(fails, c.Name+": "+c.Err.Error())
		}
	}
	switch {
	case len(fails) > 0:
		return Fail, fails
	case len(voids) > 0:
		return Invalid, voids
	}
	return Pass, nil
}

// Served is a block that a relay served before relay-3, with that relay's
// gate journal.
type Served struct {
	Journal []journal.Record
	Block   v1alpha1.BlockEntry
}

// NewCall returns an error unless relay-3, Registrable on block2, carried
// the first of calls, the directories of the calls N in order, whose offer
// its journal j3 has, both SDPs in block2 and both sides heard. A call
// before it must be on a served block, by its journal, and pass the same
// there. No call on block2 is ErrVoid, as is, when no call fails, a call
// whose g0run did not exit 0.
func NewCall(calls []string, relay3 v1alpha1.RelayEpoch, j3 []journal.Record, block2 v1alpha1.BlockEntry, served ...Served) error {
	if relay3.Spec.Block != block2.Name || relay3.Status.Node.Phase != "Registrable" {
		return fmt.Errorf("relay-3's RelayEpoch is on block %s and %q, want %s and Registrable", relay3.Spec.Block, relay3.Status.Node.Phase, block2.Name)
	}
	var void error
	for _, dir := range calls {
		c := callOf(dir)
		caller, cerr := os.ReadFile(filepath.Join(dir, c.Caller, "out", "pjsua.log"))
		callee, eerr := os.ReadFile(filepath.Join(dir, c.Callee, "out", "pjsua.log"))
		if err := errors.Join(cerr, eerr); err != nil {
			return err
		}
		sides, err := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(dir), err)
		}
		b, last := block2, true
		if g2.OfferedUnsealed(j3, sides.CallID) != nil {
			i := slices.IndexFunc(served, func(s Served) bool { return g2.OfferedUnsealed(s.Journal, sides.CallID) == nil })
			if i < 0 {
				return fmt.Errorf("%s: no relay's journal has the offer of call %s", filepath.Base(dir), sides.CallID)
			}
			b, last = served[i].Block, false
		}
		err = errors.Join(g2.InBlock(c.Caller, sides.Caller, b), g2.InBlock(c.Callee, sides.Callee, b),
			g2.Heard(dir, topology.G0a(), c))
		if err != nil {
			return err
		}
		if last {
			return cmp.Or(g0runExit(dir), void)
		}
		void = cmp.Or(void, g0runExit(dir))
	}
	return fmt.Errorf("none of %d new calls went to block 2: %w", len(calls), ErrVoid)
}

// Media returns an error unless both sides of call A, in dir, heard each
// other throughout the addition at add, and block 1's counts rose at
// 75 packets a second or more from Margin before add to 10 s after av.
func Media(dir string, counts []g2.Count, add, av time.Time) error {
	return errors.Join(g2.Steady(dir, topology.G0a(), CallA, add), g2.CountedIn(counts, add.Add(-Margin), av.Add(10*time.Second)))
}
