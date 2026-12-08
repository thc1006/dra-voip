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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// RebuildOptions are the choices of labctl rebuild: how each lab is built
// and how many cycles run.
type RebuildOptions struct {
	Up    UpOptions
	Times int
}

// RebuildRecord is G0/lab-build/rebuild-<buildID>.json in the evidence
// directory: one cycle from the running lab of PrevBuildID to the lab of
// BuildID. Seconds runs from the start of down to the end of the last
// phase, on the monotonic clock. A failure is told only by the Error of
// its Phase.
type RebuildRecord struct {
	Schema         int                `json:"schema"`
	Attempt        int                `json:"attempt"`
	PrevBuildID    string             `json:"prevBuildID"`
	BuildID        string             `json:"buildID"`
	Commit         string             `json:"commit"`
	HostRole       string             `json:"hostRole"`
	Start          time.Time          `json:"start"`
	End            time.Time          `json:"end"`
	Seconds        float64            `json:"seconds"`
	StartInventory InventoryCount     `json:"startInventory"`
	Phases         []lab.Phase        `json:"phases"`
	Residue        lab.ResidueSummary `json:"residue"`
	OK             bool               `json:"ok"`
}

// InventoryCount is the lab a rebuild cycle starts from. ImageBytes is
// the disk space its files in lab.ImageDir take.
type InventoryCount struct {
	Domains       int   `json:"domains"`
	ActiveDomains int   `json:"activeDomains"`
	Networks      int   `json:"networks"`
	Snapshots     int   `json:"snapshots"`
	Table         bool  `json:"table"`
	ImageBytes    int64 `json:"imageBytes"`
}

// Failure returns the first phase that failed and its error.
func (r RebuildRecord) Failure() (phase, reason string) {
	for _, p := range r.Phases {
		if !p.OK {
			return p.Name, p.Error
		}
	}
	return "", ""
}

// Rebuild runs o.Times cycles in a row, each from a whole running lab of
// the current build: down, the residue check and up. It writes a record
// of each, and stops with the lab as it is after a cycle that failed.
func Rebuild(ctx context.Context, e Env, o RebuildOptions) ([]RebuildRecord, error) {
	if !commitRE.MatchString(commit) {
		return nil, fmt.Errorf("lab rebuild: labctl was built without a full commit ID (%q)", commit)
	}
	var recs []RebuildRecord
	for n := 1; n <= o.Times; n++ {
		if err := ctx.Err(); err != nil {
			return recs, fmt.Errorf("lab rebuild %d: %w", n, err)
		}
		r, err := rebuildOnce(ctx, e, o, n)
		if err != nil {
			return recs, fmt.Errorf("lab rebuild %d: %w", n, err)
		}
		recs = append(recs, r)
		if err := writeRebuild(e, r); err != nil {
			return recs, err
		}
		if !r.OK {
			phase, reason := r.Failure()
			return recs, fmt.Errorf("lab rebuild %d: %s: %s", n, phase, reason)
		}
	}
	return recs, nil
}

// rebuildOnce runs cycle n. It fails without a record if the lab is not
// one to start from.
func rebuildOnce(ctx context.Context, e Env, o RebuildOptions, n int) (RebuildRecord, error) {
	s, inv, err := startingLab(ctx, e)
	if err != nil {
		return RebuildRecord{}, fmt.Errorf("%w; build one with labctl up and labctl snapshot", err)
	}
	r := RebuildRecord{Schema: 1, Attempt: n, PrevBuildID: s.Current.StateFile.BuildID, Commit: commit,
		HostRole: lab.HostRole, StartInventory: inv}
	start := e.Now()
	step := func(name string, f func() error) bool {
		t := e.Now()
		err := f()
		r.Phases = append(r.Phases, phaseOf(name, t, e.Now(), err))
		return err == nil
	}
	var t *teardown
	r.OK = step("down", func() error {
		t, err = prepareDown(ctx, e, DownOptions{})
		if err == nil {
			err = t.remove(ctx)
		}
		return err
	}) && step("residue", func() error {
		r.Residue, err = t.finish(ctx)
		return err
	})
	if r.OK {
		var b lab.BuildRecord
		b, err = Up(ctx, e, o.Up)
		r.BuildID, r.Phases = b.BuildID, append(r.Phases, b.Phases...)
		if err != nil && !slices.ContainsFunc(b.Phases, func(p lab.Phase) bool { return !p.OK }) {
			// Up failed between phases, as in publishing: the phase
			// before takes the error.
			name := "prereq"
			if len(b.Phases) > 0 {
				name = b.Phases[len(b.Phases)-1].Name
			}
			r.Phases = append(r.Phases, phaseOf(name, e.Now(), e.Now(), err))
		}
		r.OK = err == nil
	}
	end := e.Now()
	r.Start, r.End, r.Seconds = start.UTC(), end.UTC(), end.Sub(start).Seconds()
	return r, nil
}

// startingLab checks that the host holds the whole lab of the current
// build and nothing else of the lab: every VM running and with its base
// snapshot, both networks active and the table loaded. It counts what it
// found.
func startingLab(ctx context.Context, e Env) (State, InventoryCount, error) {
	var n InventoryCount
	s, err := LoadState(e.StateDir)
	if err != nil {
		return s, n, err
	}
	if s.Current == nil || s.Pending != nil {
		return s, n, errors.New("no current lab build, or one pending")
	}
	id := s.Current.StateFile.BuildID
	f, err := Discover(ctx, e)
	if err != nil {
		return s, n, err
	}
	v, err := Classify(ctx, e, f, s)
	if err != nil {
		return s, n, err
	}
	if why := slices.Concat(v.Foreign, v.Unknown, v.Consumers); len(why) > 0 {
		return s, n, fmt.Errorf("the lab is not build %s's alone: %q", id, why)
	}
	snap, err := ReadSnapshotStatus(e.StateDir, id)
	if err != nil {
		return s, n, err
	}
	if !snap.Baseline {
		return s, n, fmt.Errorf("lab build %s has no complete base snapshot", id)
	}
	for _, d := range f.Domains {
		n.Domains++
		if d.Active {
			n.ActiveDomains++
		}
		base, err := e.baseSnapshot(ctx, d.Name)
		if err != nil {
			return s, n, err
		}
		if base != nil && base.Description == snap.Generation {
			n.Snapshots++
		}
	}
	active := 0
	for _, nw := range f.Networks {
		n.Networks++
		if nw.Active {
			active++
		}
	}
	n.Table = f.Table.Present
	for _, ff := range f.Files {
		fi, err := lstat(ff.Path)
		if err != nil {
			return s, n, err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			n.ImageBytes += st.Blocks * 512
		}
	}
	vms := len(e.Lab.Names())
	if n.Domains != vms || n.ActiveDomains != vms || n.Snapshots != vms || snap.InProgress ||
		n.Networks != len(e.Lab.Networks()) || active != n.Networks || !n.Table {
		return s, n, fmt.Errorf("the lab of build %s is not whole and running: %+v, %d networks active, snapshot %+v", id, n, active, snap)
	}
	return s, n, nil
}

// writeRebuild writes r as rebuild-<buildID>.json, or as
// rebuild-after-<PrevBuildID>.json when the cycle stopped before up named
// a build: whole in the state directory's rebuilds, and to G0/lab-build
// in the evidence directory with only the reason codes of phase errors.
func writeRebuild(e Env, r RebuildRecord) error {
	name := "rebuild-" + r.BuildID + ".json"
	if r.BuildID == "" {
		name = "rebuild-after-" + r.PrevBuildID + ".json"
	}
	state, ev := filepath.Join(e.StateDir, "rebuilds"), filepath.Join(e.EvidenceDir, "G0", "lab-build")
	for _, d := range []string{state, ev} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := lab.WriteRecord(filepath.Join(state, name), r); err != nil {
		return err
	}
	r.Phases = slices.Clone(r.Phases)
	for i := range r.Phases {
		r.Phases[i].Error = reasonCodes(r.Phases[i].Error)
	}
	return lab.WriteRecord(filepath.Join(ev, name), r)
}

// reasonCode is the category and gate that start a line of an error, as
// in precondition/not-clean.
var reasonCode = regexp.MustCompile(`(?m)^([a-z][a-z-]*/[a-z0-9][a-z0-9-]*):`)

// reasonCodes returns the reason codes of error text s, the rest of which
// may name other domains, tables and paths of the host; unclassified if
// it has none.
func reasonCodes(s string) string {
	if s == "" {
		return ""
	}
	var codes []string
	for _, m := range reasonCode.FindAllStringSubmatch(s, -1) {
		if !slices.Contains(codes, m[1]) {
			codes = append(codes, m[1])
		}
	}
	if len(codes) == 0 {
		return "unclassified"
	}
	return strings.Join(codes, "; ")
}
