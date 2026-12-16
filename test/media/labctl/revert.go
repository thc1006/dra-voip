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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// NeedsRevert is builds/<buildID>/needs-revert: a run that changed the
// lab, or may have, left it. While it is there no run starts until a
// clean revert removes it.
type NeedsRevert struct {
	Schema int       `json:"schema"`
	RunID  string    `json:"runID"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

func needsRevertPath(stateDir, buildID string) string {
	return filepath.Join(buildDir(stateDir, buildID), "needs-revert")
}

// MarkNeedsRevert records that the lab must be reverted before another run.
func MarkNeedsRevert(stateDir, buildID string, n NeedsRevert) error {
	if n.Schema != schema || n.RunID == "" || n.Reason == "" {
		return fmt.Errorf("needs-revert %+v lacks its schema, run or reason", n)
	}
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(needsRevertPath(stateDir, buildID), append(b, '\n'))
}

// ReadNeedsRevert returns the mark, or nil if there is none. A mark it
// cannot read is an error, which a caller must take as a revert to do.
func ReadNeedsRevert(stateDir, buildID string) (*NeedsRevert, error) {
	var n NeedsRevert
	err := readJSON(needsRevertPath(stateDir, buildID), &n)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// ClearNeedsRevert removes the mark of run runID, which ended cleanly. The
// mark of another run stays, and is an error.
func ClearNeedsRevert(stateDir, buildID, runID string) error {
	n, err := ReadNeedsRevert(stateDir, buildID)
	switch {
	case err != nil:
		return err
	case n == nil:
		return nil
	case n.RunID != runID:
		return fmt.Errorf("needs-revert is of run %s, not %s", n.RunID, runID)
	}
	return removeNeedsRevert(stateDir, buildID)
}

// removeNeedsRevert removes any mark; a clean revert does.
func removeNeedsRevert(stateDir, buildID string) error {
	err := os.Remove(needsRevertPath(stateDir, buildID))
	if err == nil {
		err = syncDir(buildDir(stateDir, buildID))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Revert removes worker-c, if a run made it, and brings every lab VM of
// build buildID back to the base snapshot: it forces them off one at a
// time with virsh destroy, as the revert drops
// their disks' changes anyway, reverts each to the base, and only when all
// five are off on its generation starts the lab, loads the lab
// table again, which the snapshots do not hold, checks the cluster's
// Health against the snapshot's, and removes any needs-revert mark. A
// rerun takes up from revert.json: a VM reverted and
// not started since is not reverted again, while one that was started
// has a changed disk and is forced off and reverted again. Started is new
// for each revert begun from scratch, and kept when one is taken up.
// Nothing marks the lab checked: the run gates still run.
func Revert(ctx context.Context, e Env, buildID, name string) error {
	if name != lab.SnapshotName {
		return fmt.Errorf("snapshot %q is not %s", name, lab.SnapshotName)
	}
	base, err := readProgress(e.StateDir, buildID, OpCreate)
	if err != nil {
		return err
	}
	if base == nil || base.State != ProgressComplete {
		return fmt.Errorf("lab build %s has no complete base snapshot", buildID)
	}
	p, err := readProgress(e.StateDir, buildID, OpRevert)
	if err != nil {
		return err
	}
	if p == nil || p.State == ProgressComplete {
		p = &SnapshotProgress{Schema: schema, BuildID: buildID, Name: name, Op: OpRevert, Generation: base.Generation, State: ProgressInProgress, Started: e.Now().UTC()}
		for _, vm := range shutdownOrder(e.Lab) {
			p.VMs = append(p.VMs, VMStep{vm, VMPending})
		}
	}
	if p.Generation != base.Generation {
		return fmt.Errorf("revert.json is of generation %s, the base of %s", p.Generation, base.Generation)
	}
	if err := snapshotPreflight(ctx, e, buildID, p.Generation, baseAll); err != nil {
		return err
	}
	if err := RemoveWorkerC(ctx, e, buildID); err != nil {
		return err
	}
	if err := p.save(e); err != nil {
		return err
	}
	for i, s := range p.VMs {
		// A VM booted since its revert, by StartAll or anyone, has a
		// changed disk.
		if s.Step == VMDone {
			out, err := e.virsh(ctx, "domstate", lab.DomainName(s.VM))
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(out)) != "shut off" {
				s.Step = VMStarted
			}
		}
		if s.Step == VMStarted {
			p.VMs[i].Step = VMPending
		}
		if err := shutdown(ctx, e, p, i, "destroy", "before-revert/"+p.Started.Format("20060102T150405Z")); err != nil {
			return err
		}
	}
	for i, s := range p.VMs {
		if s.Step == VMDone {
			continue
		}
		if err := revertVM(ctx, e, s.VM, p.Generation); err != nil {
			return err
		}
		p.VMs[i].Step = VMDone
		if err := p.save(e); err != nil {
			return err
		}
	}
	err = startAll(ctx, e, func(vm string) error {
		p.VMs[slices.IndexFunc(p.VMs, func(s VMStep) bool { return s.VM == vm })].Step = VMStarted
		return p.save(e)
	})
	if err != nil {
		return err
	}
	p.State = ProgressComplete
	if err := p.save(e); err != nil {
		return err
	}
	if err := RestoreTable(ctx, e, buildID); err != nil {
		return err
	}
	h, err := readHealth(ctx, e)
	if err == nil {
		err = checkHealth(h, base.Health)
	}
	if err != nil {
		return fmt.Errorf("the cluster's health after the revert: %w", err)
	}
	return removeNeedsRevert(e.StateDir, buildID)
}

// revertVM reverts vm to the base snapshot and reads back that it is shut
// off on it, of generation gen.
func revertVM(ctx context.Context, e Env, vm, gen string) error {
	d := lab.DomainName(vm)
	if _, err := e.virsh(ctx, "snapshot-revert", d, lab.SnapshotName); err != nil {
		return err
	}
	state, err := e.virsh(ctx, "domstate", d)
	var cur []string
	if err == nil {
		cur, err = e.virshList(ctx, "snapshot-current", d, "--name")
	}
	var snap *snapshotXML
	if err == nil {
		snap, err = e.baseSnapshot(ctx, d)
	}
	if err == nil && (strings.TrimSpace(string(state)) != "shut off" || !slices.Equal(cur, []string{lab.SnapshotName}) || snap == nil || snap.Description != gen) {
		err = fmt.Errorf("%s is %q on snapshot %q after the revert, not shut off on %s of generation %s", d, strings.TrimSpace(string(state)), cur, lab.SnapshotName, gen)
	}
	return err
}
