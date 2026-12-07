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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// UpOptions are the choices of a lab build. BaseImage is the pinned
// Debian image, VMUser the login of the lab VMs. Snapshot takes the base
// snapshot before publishing; only rebuild sets it.
type UpOptions struct {
	BaseImage, VMUser string
	Snapshot          bool
}

// commit is the full object ID labctl was built from, set by the linker.
var commit string

var commitRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// newBuildID returns lab-<UTC time>-<4 hex digits>; tests replace it.
var newBuildID = func(now time.Time) (string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "lab-" + now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:]), nil
}

// upPhase is one phase of up after prereq.
type upPhase struct {
	name string
	run  func(context.Context, *upRun) error
}

// upPhases are the phases of up in order.
var upPhases = []upPhase{}

// upRun is one lab build under way.
type upRun struct {
	e   Env
	o   UpOptions
	a   *Attempt
	rec lab.BuildRecord
}

// Up builds the lab: prereq reads the host; only if the lab may be built
// does it make a build, pending, and run each phase; only a complete
// build becomes current. A failed phase leaves the build failed and
// pending, for labctl down.
func Up(ctx context.Context, e Env, o UpOptions) (lab.BuildRecord, error) {
	rec := lab.BuildRecord{Schema: 1, Commit: commit, ObjectFormat: "sha256", HostRole: lab.HostRole,
		Start: e.Now().UTC(), Versions: lab.DefaultVersions()}
	if !commitRE.MatchString(commit) {
		return rec, fmt.Errorf("lab up: labctl was built without a full commit ID (%q)", commit)
	}
	if o.Snapshot {
		return rec, errors.New("lab up: the snapshot phase is not available yet")
	}
	start := e.Now()
	hs, raw, err := prereq(ctx, e)
	if err != nil {
		rec.Phases = append(rec.Phases, phaseOf("prereq", start, e.Now(), err))
		return rec, fmt.Errorf("lab up: %w", err)
	}
	id, err := newBuildID(e.Now())
	if err != nil {
		return rec, err
	}
	a, err := NewAttempt(e.StateDir, id, raw)
	if err != nil {
		return rec, err
	}
	rec.BuildID, rec.HostStates = id, []lab.HostState{hs}
	rec.Phases = append(rec.Phases, phaseOf("prereq", start, e.Now(), nil))
	u := &upRun{e: e, o: o, a: a, rec: rec}
	for _, p := range upPhases {
		if err := u.phase(ctx, p); err != nil {
			u.rec.End = e.Now().UTC()
			return u.rec, errors.Join(fmt.Errorf("lab up: %s: %w", p.name, err), a.Fail(p.name, err))
		}
	}
	u.rec.End = e.Now().UTC()
	return u.rec, a.Publish()
}

// phase runs p between two reads of the host state.
func (u *upRun) phase(ctx context.Context, p upPhase) error {
	start := u.e.Now()
	err := u.hostState(ctx, "before:"+p.name)
	if err == nil {
		err = p.run(ctx, u)
	}
	if err == nil {
		err = u.hostState(ctx, "after:"+p.name)
	}
	u.rec.Phases = append(u.rec.Phases, phaseOf(p.name, start, u.e.Now(), err))
	return err
}

func (u *upRun) hostState(ctx context.Context, phase string) error {
	hs, raw, err := ReadHostState(ctx, u.e, phase)
	if err == nil {
		err = u.a.WriteHost(raw)
	}
	if err == nil {
		u.rec.HostStates = append(u.rec.HostStates, hs)
	}
	return err
}

// phaseOf records a phase; Seconds comes from the monotonic clock when
// start and end carry it.
func phaseOf(name string, start, end time.Time, err error) lab.Phase {
	p := lab.Phase{Name: name, Start: start.UTC(), End: end.UTC(), Seconds: end.Sub(start).Seconds(), OK: err == nil}
	if err != nil {
		p.Error = err.Error()
	}
	return p
}
