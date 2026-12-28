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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// UpOptions are the choices of a lab build. BaseImage is the pinned
// Debian image, VMUser the login of the lab VMs. Snapshot takes the base
// snapshot before publishing; only rebuild sets it.
type UpOptions struct {
	BaseImage, VMUser, DiskCache string
	Snapshot                     bool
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
var upPhases = []upPhase{
	{"boot-files", bootFiles},
	{"disks", disks},
	{"seeds", seeds},
	{"networks", networks},
	{"table", table},
	{"injector", injector},
	{"domains", domains},
	{"first-boot", firstBoot},
	{"cluster", clusterPhase},
	{"images", imagesPhase},
	{"checks", func(ctx context.Context, u *upRun) error { return Checks(ctx, u.e, &u.rec) }},
}

// upRun is one lab build under way.
type upRun struct {
	e   Env
	o   UpOptions
	a   *Attempt
	rec lab.BuildRecord
	// base is the checked base image.
	base string
}

// Up builds the lab: prereq reads the host; only if the lab may be built
// does it make a build, pending, and run each phase; only a complete
// build becomes current. A failed phase leaves the build failed and
// pending, for labctl down.
func Up(ctx context.Context, e Env, o UpOptions) (lab.BuildRecord, error) {
	rec := lab.BuildRecord{Schema: 1, Commit: commit, ObjectFormat: "sha256", HostRole: lab.HostRole,
		Start: e.Now().UTC(), Versions: lab.DefaultVersions(), DiskCache: o.DiskCache}
	if !commitRE.MatchString(commit) {
		return rec, fmt.Errorf("lab up: labctl was built without a full commit ID (%q)", commit)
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
	rec.EtcBaseline.Files, rec.EtcBaseline.SHA256 = etcFiles(raw.EtcBaseline), hexSHA256(raw.EtcBaseline)
	rec.Phases = append(rec.Phases, phaseOf("prereq", start, e.Now(), nil))
	u := &upRun{e: e, o: o, a: a, rec: rec}
	phases := upPhases
	if o.Snapshot {
		phases = append(slices.Clone(phases), upPhase{"snapshot", func(ctx context.Context, u *upRun) error {
			return Snapshot(ctx, u.e, u.rec.BuildID, lab.SnapshotName)
		}})
	}
	for _, p := range phases {
		if err := u.phase(ctx, p); err != nil {
			err = fmt.Errorf("lab up: %s: %w", p.name, err)
			return u.rec, errors.Join(err, a.Fail(p.name, err), u.aptHolds(context.WithoutCancel(ctx)), u.writeRecord())
		}
	}
	if err := errors.Join(u.aptHolds(ctx), u.writeRecord()); err != nil {
		return u.rec, errors.Join(err, a.Fail("record", err))
	}
	return u.rec, a.Publish()
}

// etcFiles counts the files of an /etc baseline.
func etcFiles(b []byte) int {
	var etc etcBaseline
	if decodeStrict(b, &etc) != nil {
		return 0
	}
	return len(etc.AppArmor) + len(etc.Qemu)
}

// aptHolds records the apt holds of the build's first host read, those
// the last read has beside them, and each held package dpkg has installed.
func (u *upRun) aptHolds(ctx context.Context) error {
	hs := u.rec.HostStates
	before, held := hs[0].AptHolds, hs[len(hs)-1].AptHolds
	u.rec.AptHoldsBefore = before
	u.rec.AptHoldsAdded = slices.DeleteFunc(slices.Clone(held), func(p string) bool { return slices.Contains(before, p) })
	if len(held) == 0 {
		return nil
	}
	out, _, err := u.e.Exec(ctx, slices.Concat([]string{"dpkg-query", "-W", "-f", dpkgFormat}, held), nil)
	if err != nil {
		return fmt.Errorf("versions of the held packages: %w", err)
	}
	u.rec.AptHoldSet = installedDebs(out)
	return nil
}

// writeRecord writes build.json and its copy in the evidence directory,
// byte for byte the same.
func (u *upRun) writeRecord() error {
	u.rec.End = u.e.Now().UTC()
	// Errors name local paths; the record goes into evidence, which names
	// no user or home directory. state.json keeps them whole.
	rec := u.rec
	rec.Phases = slices.Clone(u.rec.Phases)
	pairs := []string{u.e.StateDir, "$STATE", u.e.EvidenceDir, "$EVIDENCE"}
	if home, err := os.UserHomeDir(); err == nil {
		pairs = append(pairs, home, "~")
	}
	for i := range rec.Phases {
		rec.Phases[i].Error = strings.NewReplacer(pairs...).Replace(rec.Phases[i].Error)
	}
	p := filepath.Join(u.a.dir(), "build.json")
	if err := lab.WriteRecord(p, rec); err != nil {
		return err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	ev := filepath.Join(u.e.EvidenceDir, "lab-build", u.rec.BuildID)
	if err := os.MkdirAll(ev, 0o700); err != nil {
		return err
	}
	return WriteFile(filepath.Join(ev, "build.json"), b)
}

// phase runs p between two reads of the host state.
func (u *upRun) phase(ctx context.Context, p upPhase) error {
	start := u.e.Now()
	err := u.hostState(ctx, "before:"+p.name)
	var lows *lab.Lows
	if err == nil {
		// A copy: the seeds phase sets u.e.SSH while the sampler reads.
		e := u.e
		l, runErr, readErr := withLows(func() (hostUse, error) { return readHostUse(e) }, func() error { return p.run(ctx, u) })
		if readErr == nil {
			lows = &l
		}
		err = errors.Join(runErr, readErr)
	}
	if err == nil {
		err = u.hostState(ctx, "after:"+p.name)
	}
	done := phaseOf(p.name, start, u.e.Now(), err)
	done.Lows = lows
	u.rec.Phases = append(u.rec.Phases, done)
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
