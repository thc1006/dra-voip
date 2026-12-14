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

package faults

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Step is a fault of a run: the drop of what Match selects, injected as
// ID of Kind at On after the run's start, and made to only count at Off
// unless Off is zero.
type Step struct {
	ID    string
	Kind  runjson.InjectionKind
	Match string
	On    time.Duration
	Off   time.Duration
}

// Injector loads lab injections through nftclock, as g0a.NFT does.
type Injector interface {
	InjectHold(id string, kind runjson.InjectionKind, match string) (runjson.Injection, string, error)
	Inject(id string, kind runjson.InjectionKind, rule string) (runjson.Injection, error)
	Counter(id string) (int64, error)
}

// Runner injects the steps of a run through Inj, each when Now reaches
// its time, waiting with Sleep.
type Runner struct {
	Inj   Injector
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
}

// load is step i's drop, or with off its release, at d.
type load struct {
	d   time.Duration
	i   int
	off bool
}

// Run injects steps at their times after start and returns the records
// of the drops and of their releases, injection ID-off of kind unblock.
// Before a release it reads the drop's counter into the drop's record, as
// the release resets it. A drop nft did not take is recorded, not an
// error, and has no release.
func (r Runner) Run(ctx context.Context, start time.Time, steps []Step) ([]runjson.Injection, error) {
	var loads []load
	for i, s := range steps {
		taken := func(o Step) bool { return o.ID == s.ID || o.ID == s.ID+"-off" || o.ID+"-off" == s.ID }
		if s.On < 0 || s.Off != 0 && s.Off <= s.On || slices.ContainsFunc(steps[:i], taken) {
			return nil, fmt.Errorf("step %s: its ID or its release's is another step's, or not 0 <= on < off", s.ID)
		}
		loads = append(loads, load{d: s.On, i: i})
		if s.Off != 0 {
			loads = append(loads, load{d: s.Off, i: i, off: true})
		}
	}
	slices.SortStableFunc(loads, func(a, b load) int { return cmp.Compare(a.d, b.d) })
	var (
		ins     []runjson.Injection
		errs    []error
		held    = map[int]int{} // step to its drop's record
		release = map[int]string{}
	)
	for _, l := range loads {
		if err := r.Sleep(ctx, start.Add(l.d).Sub(r.Now())); err != nil {
			return ins, errors.Join(append(errs, err)...)
		}
		s := steps[l.i]
		if !l.off {
			in, rel, err := r.Inj.InjectHold(s.ID, s.Kind, s.Match)
			held[l.i], release[l.i] = len(ins), rel
			ins, errs = append(ins, in), append(errs, err)
			continue
		}
		if release[l.i] == "" {
			continue
		}
		n, err := r.Inj.Counter(s.ID)
		if err == nil {
			ins[held[l.i]].NFTCounter = &runjson.NFTCounter{After: n}
		}
		in, ierr := r.Inj.Inject(s.ID+"-off", "unblock", release[l.i])
		ins, errs = append(ins, in), append(errs, err, ierr)
	}
	return ins, errors.Join(errs...)
}

// Count reads the count of each drop in ins that nft took and that is
// still held, as its release would have, into its record.
func Count(inj Injector, ins []runjson.Injection) error {
	var errs []error
	for i, in := range ins {
		if !in.Observed || in.Kind == "unblock" || in.NFTCounter != nil {
			continue
		}
		n, err := inj.Counter(string(in.ID))
		if err == nil {
			ins[i].NFTCounter = &runjson.NFTCounter{After: n}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
