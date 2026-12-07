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
	"encoding/json"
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
