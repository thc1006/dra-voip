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

// Package labctl builds and tears down the lab on the lab host. It runs
// every outside command through a lab.Exec.
package labctl

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// AttemptState is where a lab build stands.
type AttemptState string

const (
	StatePending AttemptState = "pending"
	StateReady   AttemptState = "ready"
	StateFailed  AttemptState = "failed"
)

// StateFile is builds/<buildID>/state.json. A failed build names its phase.
type StateFile struct {
	Schema  int          `json:"schema"`
	BuildID string       `json:"buildID"`
	State   AttemptState `json:"state"`
	Phase   string       `json:"phase,omitempty"`
	Error   string       `json:"error,omitempty"`
	Updated time.Time    `json:"updated"`
}

// Resource is one outside object of a build, recorded before it is made.
type Resource struct {
	Kind   string            `json:"kind"`
	Name   string            `json:"name"`
	Step   string            `json:"step"`
	Detail map[string]string `json:"detail,omitempty"`
}

// Inventory is builds/<buildID>/resources.json.
type Inventory struct {
	Schema    int        `json:"schema"`
	BuildID   string     `json:"buildID"`
	Resources []Resource `json:"resources"`
}

// Attempt is one lab build as its files record it.
type Attempt struct {
	StateFile StateFile
	Inventory Inventory
	stateDir  string
}

const (
	schema       = 1
	pendingName  = "pending"
	stateName    = "state.json"
	resourceName = "resources.json"
)

// writeData writes a file; tests replace it to fail a write.
var writeData = (*os.File).Write

func buildDir(stateDir, id string) string { return filepath.Join(stateDir, "builds", id) }

// NewAttempt starts build buildID: its directory, state.json (pending) and
// an empty resources.json, and only then the pointer pending.
func NewAttempt(stateDir, buildID string) (*Attempt, error) {
	if err := lab.CheckBuildID(buildID); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "builds"), 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(buildDir(stateDir, buildID), 0o700); err != nil {
		return nil, err
	}
	a := &Attempt{
		StateFile: StateFile{Schema: schema, BuildID: buildID, State: StatePending, Updated: time.Now().UTC()},
		Inventory: Inventory{Schema: schema, BuildID: buildID, Resources: []Resource{}},
		stateDir:  stateDir,
	}
	err := a.writeJSON(stateName, a.StateFile)
	if err == nil {
		err = a.writeJSON(resourceName, a.Inventory)
	}
	if err == nil {
		err = createFile(filepath.Join(stateDir, pendingName), []byte(buildID+"\n"))
	}
	if err != nil {
		return nil, fmt.Errorf("lab build %s: %w", buildID, err)
	}
	return a, nil
}

func (a *Attempt) dir() string { return buildDir(a.stateDir, a.StateFile.BuildID) }

func (a *Attempt) writeJSON(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(a.dir(), name), append(b, '\n'))
}

// writeFile replaces path so that a crash or a full disk leaves the old
// file or the new one, never part of it.
func writeFile(path string, data []byte) error { return place(path, data, os.Rename) }

// createFile is writeFile for a path that must not exist.
func createFile(path string, data []byte) error { return place(path, data, os.Link) }

func place(path string, data []byte, move func(oldpath, newpath string) error) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = writeData(f, data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = move(f.Name(), path)
	}
	_ = os.Remove(f.Name()) // gone after a rename
	if err == nil {
		err = syncDir(dir)
	}
	return err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
