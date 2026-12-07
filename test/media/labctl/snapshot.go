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
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// Ops, states and VM steps of a SnapshotProgress.
const (
	OpCreate = "create"
	OpRevert = "revert"

	ProgressInProgress = "in-progress"
	ProgressComplete   = "complete"

	VMPending = "pending"
	VMShutOff = "shut-off"
	VMDone    = "done"
	VMStarted = "started"
)

// SnapshotProgress is builds/<buildID>/snapshot.json (Op create) or
// revert.json (Op revert). The five VMs are not one transaction, so each
// VM's step is on disk as soon as it is taken; a rerun takes up from it.
// Generation, <buildID>/<n>, is the description of each VM's snapshot.
type SnapshotProgress struct {
	Schema     int       `json:"schema"`
	BuildID    string    `json:"buildID"`
	Name       string    `json:"name"`
	Op         string    `json:"op"`
	Generation string    `json:"generation"`
	State      string    `json:"state"`
	VMs        []VMStep  `json:"vms"`
	Started    time.Time `json:"started"`
	Updated    time.Time `json:"updated"`
}

// VMStep is how far one VM is: pending, shut-off, done or started.
type VMStep struct {
	VM   string `json:"vm"`
	Step string `json:"step"`
}

func progressFile(op string) string {
	if op == OpRevert {
		return "revert.json"
	}
	return "snapshot.json"
}

// readProgress returns the progress of op, or nil if there is none. It
// takes the lab to be G0b's.
func readProgress(stateDir, buildID, op string) (*SnapshotProgress, error) {
	var p SnapshotProgress
	err := readJSON(filepath.Join(buildDir(stateDir, buildID), progressFile(op)), &p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case p.Schema != schema || p.BuildID != buildID || p.Op != op || p.Name != lab.SnapshotName ||
		!slices.Contains([]string{ProgressInProgress, ProgressComplete}, p.State) || !strings.HasPrefix(p.Generation, buildID+"/"):
		return nil, fmt.Errorf("%s does not fit build %s", progressFile(op), buildID)
	}
	// A list that is not every lab VM in shutdown order, from a hand edit
	// or another labctl, would let a revert skip a VM.
	steps := []string{VMPending, VMShutOff, VMDone}
	if op == OpRevert {
		steps = append(steps, VMStarted)
	}
	var names []string
	for _, s := range p.VMs {
		if !slices.Contains(steps, s.Step) {
			return nil, fmt.Errorf("%s has step %q for %s", progressFile(op), s.Step, s.VM)
		}
		names = append(names, s.VM)
	}
	if want := shutdownOrder(lab.G0b()); !slices.Equal(names, want) {
		return nil, fmt.Errorf("%s lists VMs %q, want %q", progressFile(op), names, want)
	}
	return &p, nil
}

// shutdownOrder is the order the lab VMs shut down: the control plane last.
func shutdownOrder(l lab.Lab) []string {
	n := l.Names()
	slices.Reverse(n)
	return n
}

// writeProgress replaces the progress file of p.Op.
func writeProgress(stateDir string, p *SnapshotProgress) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(buildDir(stateDir, p.BuildID), progressFile(p.Op)), append(b, '\n'))
}

// SnapshotStatus is what g0run needs of build's snapshots: whether the
// base snapshot is complete and of which generation, and whether a
// snapshot or revert is half done.
type SnapshotStatus struct {
	Baseline, InProgress bool
	Generation           string
}

// ReadSnapshotStatus reads snapshot.json and revert.json of build. A file
// that cannot be read is an error, never a status.
func ReadSnapshotStatus(stateDir, buildID string) (SnapshotStatus, error) {
	var s SnapshotStatus
	for _, op := range []string{OpCreate, OpRevert} {
		p, err := readProgress(stateDir, buildID, op)
		if err != nil {
			return SnapshotStatus{}, err
		}
		switch {
		case p == nil:
		case p.State == ProgressInProgress:
			s.InProgress = true
		case op == OpCreate:
			s.Baseline, s.Generation = true, p.Generation
		}
	}
	return s, nil
}

type snapshotXML struct {
	Name        string `xml:"name"`
	Description string `xml:"description"`
	State       string `xml:"state"`
	UUID        string `xml:"domain>uuid"`
}

// baseSnapshot reads the base snapshot of domain d; nil if it has none.
func (e Env) baseSnapshot(ctx context.Context, d string) (*snapshotXML, error) {
	names, err := e.virshList(ctx, "snapshot-list", d, "--name")
	if err != nil || !slices.Contains(names, lab.SnapshotName) {
		return nil, err
	}
	out, err := e.virsh(ctx, "snapshot-dumpxml", d, lab.SnapshotName)
	if err != nil {
		return nil, err
	}
	var s snapshotXML
	if err := xml.Unmarshal(out, &s); err != nil {
		return nil, fmt.Errorf("%s: snapshot XML: %w", d, err)
	}
	return &s, nil
}

// What snapshotPreflight wants of each VM's base snapshot: none, as for a
// snapshot begun from scratch; none or one of the generation, as for one
// taken up; or one of the generation taken shut off, as for a revert.
const (
	baseNone = iota
	baseSame
	baseAll
)

// snapshotPreflight changes nothing. It wants buildID to be current or
// pending, each lab domain to carry it, its state and snapshots to be
// readable, and each base snapshot to be as mode says.
func snapshotPreflight(ctx context.Context, e Env, buildID, gen string, mode int) error {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return err
	}
	if (s.Current == nil || s.Current.StateFile.BuildID != buildID) && (s.Pending == nil || s.Pending.StateFile.BuildID != buildID) {
		return fmt.Errorf("lab build %s is neither current nor pending", buildID)
	}
	var errs []error
	for _, vm := range e.Lab.Names() {
		d := lab.DomainName(vm)
		x, err := e.virsh(ctx, "dumpxml", d)
		var m lab.LabMeta
		if err == nil {
			m, err = lab.ParseLabMetadata(x)
		}
		if err == nil && m.Build != buildID {
			err = fmt.Errorf("%s is of lab build %q, not %s", d, m.Build, buildID)
		}
		if err == nil {
			_, err = e.virsh(ctx, "domstate", d)
		}
		var snap *snapshotXML
		if err == nil {
			snap, err = e.baseSnapshot(ctx, d)
		}
		switch {
		case err != nil:
		case snap == nil && mode == baseAll:
			err = fmt.Errorf("%s has no %s", d, lab.SnapshotName)
		case snap == nil:
		case mode == baseNone || snap.Description != gen:
			err = fmt.Errorf("%s has %s of generation %q, and this one is %s; delete it with virsh snapshot-delete first", d, lab.SnapshotName, snap.Description, gen)
		case mode == baseAll && snap.State != "shutoff":
			err = fmt.Errorf("%s has %s taken %s, not shut off", d, lab.SnapshotName, snap.State)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
