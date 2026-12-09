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
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// loadedTable returns the lab table that build buildID, the current or
// the pending one, loaded.
func loadedTable(e Env, buildID string) (Resource, error) {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return Resource{}, err
	}
	a := s.Current
	if a == nil || a.StateFile.BuildID != buildID {
		a = s.Pending
	}
	if a == nil || a.StateFile.BuildID != buildID {
		return Resource{}, fmt.Errorf("lab build %s is neither the current nor the pending one", buildID)
	}
	r, ok := recordOf(a, KindTable, tableName)
	if !ok || r.Step != StepCreated {
		return Resource{}, fmt.Errorf("lab build %s has not loaded table %s", buildID, tableName)
	}
	return r, nil
}

// CheckTable returns an error unless the lab table lists, counters aside,
// as build buildID loaded it: a run left none of its rules there.
func CheckTable(ctx context.Context, e Env, buildID string) error {
	r, err := loadedTable(e, buildID)
	if err != nil {
		return err
	}
	listing, err := e.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab")
	if err != nil {
		return err
	}
	if got := hexSHA256(listing); got != r.Detail["sha256"] {
		return fmt.Errorf("table %s lists with SHA-256 %s, not %s as loaded", tableName, got, r.Detail["sha256"])
	}
	return nil
}

// RestoreTable loads the lab table of build buildID again, which drops
// every rule a run added, and checks it.
func RestoreTable(ctx context.Context, e Env, buildID string) error {
	text, err := os.ReadFile(filepath.Join(buildDir(e.StateDir, buildID), "table.nft"))
	if err != nil {
		return err
	}
	c, err := lab.Sudo(lab.SudoCall{Argv: []string{"nft", "-f", "-"}, Stdin: text}, e.StateDir)
	if err != nil {
		return err
	}
	if _, _, err := e.Exec(ctx, c.Argv, c.Stdin); err != nil {
		return fmt.Errorf("sudo nft -f -: %w", err)
	}
	return CheckTable(ctx, e, buildID)
}
