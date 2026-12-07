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

package g0b

import (
	"context"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/labctl"
)

// PreCheckGates are the gates PreCheck takes, in order, before any
// monitor starts.
var PreCheckGates = GateNames[:3]

// PreCheck takes the gates that need no monitor, in order, and stops at
// the first that holds the run back: a current build, which Deps.Build
// must be the record of; no needs-revert mark; and no snapshot or revert
// half done. They read only local files, so a lab with every VM shut off
// for a snapshot is held back for that, not for VMs that do not answer.
func PreCheck(ctx context.Context, d Deps, rc RunContext) ([]string, error) {
	id := d.Build.BuildID
	checks := []func() []string{
		func() []string {
			s, err := labctl.LoadState(d.StateDir)
			switch {
			case err != nil:
				return []string{reason("lab-build", "%v", err)}
			case s.Current == nil && s.Pending != nil:
				return []string{reason("lab-build", "no current lab build; build %s is %s", s.Pending.StateFile.BuildID, s.Pending.StateFile.State)}
			case s.Current == nil:
				return []string{reason("lab-build", "no current lab build")}
			case s.Current.StateFile.BuildID != id:
				return []string{reason("lab-build", "current is build %s, the record read is of %q", s.Current.StateFile.BuildID, id)}
			}
			return nil
		},
		func() []string {
			n, err := labctl.ReadNeedsRevert(d.StateDir, id)
			switch {
			case err != nil:
				return []string{reason("needs-revert", "%v; revert the lab", err)}
			case n != nil:
				return []string{reason("needs-revert", "run %s left the lab to revert (%s, %s); run labctl revert", n.RunID, n.Reason, n.At.Format(time.RFC3339))}
			}
			return nil
		},
		func() []string {
			s, err := labctl.ReadSnapshotStatus(d.StateDir, id)
			switch {
			case err != nil:
				return []string{reason("lab-snapshot-state", "%v", err)}
			case s.InProgress:
				return []string{reason("lab-snapshot-state", "a snapshot or revert of build %s is half done; finish it with labctl", id)}
			}
			return nil
		},
	}
	for _, c := range checks {
		if why := c(); len(why) > 0 {
			return why, nil
		}
	}
	return nil, nil
}

// PreCheckRan returns the gates a PreCheck with reasons why took: up to
// the one that held the run back.
func PreCheckRan(why []string) []string {
	for i, g := range PreCheckGates {
		if slices.ContainsFunc(why, func(r string) bool { return gateOf(r) == g }) {
			return PreCheckGates[:i+1]
		}
	}
	return PreCheckGates
}
