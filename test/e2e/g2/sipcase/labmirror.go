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
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// A labMirror gives the UAs uas of run runID on lab l the trigger files
// that the driver creates in dir/triggers, as kind's UAs see them in their
// /triggers.
type labMirror struct {
	e     lab.Exec
	s     lab.SSH
	l     lab.Lab
	uas   []string
	dir   string
	runID string
	sent  []string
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
