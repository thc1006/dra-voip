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
	"slices"
	"syscall"
)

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
