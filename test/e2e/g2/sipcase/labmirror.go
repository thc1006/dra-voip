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

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// A labMirror gives the UAs uas of run runID on lab l the trigger files
// that the driver creates in dir/triggers, as kind's UAs see them in their
// /triggers, and gives the driver the UAs' steps.
type labMirror struct {
	e     lab.Exec
	s     lab.SSH
	l     lab.Lab
	uas   []string
	dir   string
	runID string
	sent  []string
}

// mirrorEvery is how often a labMirror looks for triggers and steps.
const mirrorEvery = 500 * time.Millisecond

// run mirrors the triggers and the steps until ctx ends, and returns the
// errors of the last pass that ctx did not cut short.
func (m *labMirror) run(ctx context.Context) error {
	tick := time.NewTicker(mirrorEvery)
	defer tick.Stop()
	var last error
	for {
		if err := errors.Join(m.triggers(ctx), m.steps(ctx)); ctx.Err() == nil {
			last = err
		}
		select {
		case <-ctx.Done():
			return last
		case <-tick.C:
		}
	}
}

// triggers touches each trigger file of m.dir not sent yet in the run's
// triggers directory on each VM of m.uas, one ssh each, and appends a line
// per touch to dir/triggers.tsv: the file, the VM, and the times before
// and after the ssh. A file is sent once all its touches succeeded.
func (m *labMirror) triggers(ctx context.Context) (err error) {
	files, err := os.ReadDir(filepath.Join(m.dir, "triggers"))
	if err != nil {
		return err
	}
	vms, err := labVMs(m.l, m.uas)
	if err != nil {
		return err
	}
	tsv, err := os.OpenFile(filepath.Join(m.dir, "triggers.tsv"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tsv.Close()) }()
	for _, f := range files {
		if slices.Contains(m.sent, f.Name()) {
			continue
		}
		p := path.Join(labTriggers(m.runID), f.Name())
		if err := lab.RemotePath("trigger", p); err != nil {
			return err
		}
		for _, vm := range vms {
			argv, err := m.s.Argv(vm.Mgmt, []string{"touch", "--", p})
			start := time.Now()
			if err == nil {
				_, _, err = m.e(ctx, argv, nil)
			}
			if err != nil {
				return fmt.Errorf("trigger %s on %s: %w", f.Name(), vm.Name, err)
			}
			if _, err := fmt.Fprintf(tsv, "%s\t%s\t%s\t%s\n", f.Name(), vm.Name, start.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				return err
			}
		}
		m.sent = append(m.sent, f.Name())
	}
	return nil
}

// steps copies each UA's steps.jsonl from its VM to dir/live/UA, whole and
// by a rename, so that the driver reads the UAs' progress during the run
// as it does on kind; a UA that has written none yet is skipped.
func (m *labMirror) steps(ctx context.Context) error {
	for _, ua := range m.uas {
		vm, err := m.l.HostOf(ua)
		if err != nil {
			return err
		}
		remote := path.Join(g0b.RunsDir, m.runID, ua, "out/steps.jsonl")[1:]
		b, err := fs.ReadFile(m.s.FS(ctx, m.e, vm.Mgmt), remote)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading %s's steps: %w", ua, err)
		}
		live := filepath.Join(m.dir, "live", ua)
		err = os.MkdirAll(live, 0o755)
		if err == nil {
			err = os.WriteFile(filepath.Join(live, "steps.jsonl.new"), b, 0o644)
		}
		if err == nil {
			err = os.Rename(filepath.Join(live, "steps.jsonl.new"), filepath.Join(live, "steps.jsonl"))
		}
		if err != nil {
			return err
		}
	}
	return nil
}
