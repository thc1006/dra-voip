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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

// Kinds and steps of a Resource. intent is on disk before the action,
// created once it succeeded, removed once teardown has seen the resource
// gone.
const (
	KindDomain  = "domain"
	KindNetwork = "network"
	KindTable   = "table"
	KindFile    = "file"
	KindDir     = "dir"
	// KindInjector is the injection point, named lab.InjectorNetns.
	KindInjector = "injector"

	StepIntent  = "intent"
	StepCreated = "created"
	StepRemoved = "removed"
)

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

// State is the builds that the pointer files current and pending name.
type State struct {
	Current, Pending *Attempt
}

// HostRaw is what one read of the host state printed.
type HostRaw struct {
	Phase                                         string
	Ruleset, Tables, IPRule, Table52, EtcBaseline []byte
}

// etcBaseline is host/etc-baseline.json: the SHA-256 of each file in
// /etc/apparmor.d/libvirt and, by relative path, under /etc/libvirt/qemu.
type etcBaseline struct {
	AppArmor map[string]string `json:"appArmor"`
	Qemu     map[string]string `json:"qemu"`
}

// ErrStateUnknown is a state file that cannot be read or does not fit the
// others. It never means that there is no build.
var ErrStateUnknown = errors.New("lab state unknown")

const (
	schema       = 1
	prereqPhase  = "before:prereq"
	pendingName  = "pending"
	currentName  = "current"
	stateName    = "state.json"
	resourceName = "resources.json"
)

var (
	phaseRE = regexp.MustCompile(`^(before|after):[a-z0-9-]+$`)
	// phaseNameRE is a phase of up or rebuild, such as first-boot.
	phaseNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// Tests replace these: writeData to fail a write, interrupt to stop after a
// step as if the process had ended there.
var (
	writeData = (*os.File).Write
	interrupt = func(step string) error { return nil }
)

func unknown(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrStateUnknown, fmt.Sprintf(format, a...))
}

func buildDir(stateDir, id string) string { return filepath.Join(stateDir, "builds", id) }

// NewAttempt starts build buildID: its directory, state.json (pending), an
// empty resources.json and the prereq host state, and only then the
// pointer pending. So pending always comes with the baseline teardown
// reads.
func NewAttempt(stateDir, buildID string, raw HostRaw) (*Attempt, error) {
	if err := lab.CheckBuildID(buildID); err != nil {
		return nil, err
	}
	if raw.Phase != prereqPhase {
		return nil, fmt.Errorf("the first host state of a build is %s, not %q", prereqPhase, raw.Phase)
	}
	var etc etcBaseline
	if err := decodeStrict(raw.EtcBaseline, &etc); err != nil || etc.AppArmor == nil || etc.Qemu == nil {
		return nil, fmt.Errorf("etc baseline %q does not list both directories: %v", raw.EtcBaseline, err)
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
		err = a.WriteHost(raw)
	}
	if err == nil {
		err = interrupt("host")
	}
	if err == nil {
		err = CreateFile(filepath.Join(stateDir, pendingName), []byte(buildID+"\n"))
	}
	if err != nil {
		return nil, fmt.Errorf("lab build %s: %w", buildID, err)
	}
	return a, nil
}

func (a *Attempt) dir() string { return buildDir(a.stateDir, a.StateFile.BuildID) }

// WriteHost writes one read of the host state to host/, each output in a
// file named for the phase, such as tables-before-prereq.txt; the /etc
// baseline of prereq is etc-baseline.json. It never replaces a file.
func (a *Attempt) WriteHost(raw HostRaw) error {
	if !phaseRE.MatchString(raw.Phase) {
		return fmt.Errorf("host state phase %q is not before:<phase> or after:<phase>", raw.Phase)
	}
	host := filepath.Join(a.dir(), "host")
	if err := os.Mkdir(host, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	p := strings.Replace(raw.Phase, ":", "-", 1)
	files := map[string][]byte{"tables-" + p + ".txt": raw.Tables, "ruleset-" + p + ".txt": raw.Ruleset,
		"ip-rule-" + p + ".txt": raw.IPRule, "table52-" + p + ".txt": raw.Table52}
	if raw.Phase == prereqPhase {
		files["etc-baseline.json"] = raw.EtcBaseline
	} else if raw.EtcBaseline != nil {
		files["etc-"+p+".json"] = raw.EtcBaseline
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := CreateFile(filepath.Join(host, name), files[name]); err != nil {
			return err
		}
	}
	return nil
}

// Fail records that phase failed with err. Only a pending build can fail.
func (a *Attempt) Fail(phase string, err error) error {
	if a.StateFile.State != StatePending {
		return fmt.Errorf("lab build %s is %s, not pending", a.StateFile.BuildID, a.StateFile.State)
	}
	if !phaseNameRE.MatchString(phase) || err == nil {
		return fmt.Errorf("lab build %s: a failure needs a phase name and an error, not %q and %v", a.StateFile.BuildID, phase, err)
	}
	f := a.StateFile
	f.State, f.Phase, f.Error, f.Updated = StateFailed, phase, err.Error(), time.Now().UTC()
	if err := a.writeJSON(stateName, f); err != nil {
		return err
	}
	a.StateFile = f
	return nil
}

// Publish makes a complete build current: state.json becomes ready, then
// current names the build, then pending goes. A crash between two steps
// leaves a state LoadState reads.
func (a *Attempt) Publish() error {
	id := a.StateFile.BuildID
	if a.StateFile.State != StatePending {
		return fmt.Errorf("lab build %s is %s, not pending", id, a.StateFile.State)
	}
	pending := filepath.Join(a.stateDir, pendingName)
	if b, err := os.ReadFile(pending); err != nil || string(b) != id+"\n" {
		return fmt.Errorf("pending does not name lab build %s: %q %v", id, b, err)
	}
	f := a.StateFile
	f.State, f.Updated = StateReady, time.Now().UTC()
	err := a.writeJSON(stateName, f)
	if err == nil {
		a.StateFile = f
		err = interrupt("state")
	}
	if err == nil {
		err = CreateFile(filepath.Join(a.stateDir, currentName), []byte(id+"\n"))
	}
	if err == nil {
		err = interrupt("current")
	}
	if err == nil {
		err = os.Remove(pending)
	}
	if err == nil {
		err = syncDir(a.stateDir)
	}
	if err == nil {
		err = interrupt("pending")
	}
	return err
}

// Intent records r as about to be made. It must be new to the inventory,
// or removed, as a VM made again in one build is.
func (a *Attempt) Intent(r Resource) error {
	r.Step, r.Detail = StepIntent, maps.Clone(r.Detail)
	res := slices.Clone(a.Inventory.Resources)
	switch i := a.find(r); {
	case i < 0:
		res = append(res, r)
	case res[i].Step == StepRemoved:
		res[i] = r
	default:
		return fmt.Errorf("lab build %s already records %s %s", a.StateFile.BuildID, r.Kind, r.Name)
	}
	return a.saveResources(res)
}

// Created records that r was made; r.Detail, if set, is what identifies it,
// such as a UUID.
func (a *Attempt) Created(r Resource) error { return a.advance(r, StepCreated) }

// Removed records that r is gone. Its details stay.
func (a *Attempt) Removed(r Resource) error { return a.advance(r, StepRemoved) }

func (a *Attempt) find(r Resource) int {
	return slices.IndexFunc(a.Inventory.Resources, func(x Resource) bool { return x.Kind == r.Kind && x.Name == r.Name })
}

func (a *Attempt) advance(r Resource, step string) error {
	i := a.find(r)
	if i < 0 {
		return fmt.Errorf("lab build %s does not record %s %s", a.StateFile.BuildID, r.Kind, r.Name)
	}
	res := slices.Clone(a.Inventory.Resources)
	if step == StepCreated && res[i].Step != StepIntent {
		return fmt.Errorf("%s %s is %s, not intent", r.Kind, r.Name, res[i].Step)
	}
	res[i].Step = step
	if r.Detail != nil {
		res[i].Detail = maps.Clone(r.Detail)
	}
	return a.saveResources(res)
}

func (a *Attempt) saveResources(res []Resource) error {
	inv := a.Inventory
	inv.Resources = res
	if err := checkResources(res); err != nil {
		return err
	}
	if err := a.writeJSON(resourceName, inv); err != nil {
		return err
	}
	a.Inventory = inv
	return nil
}

func checkResources(res []Resource) error {
	if res == nil {
		return errors.New("resources.json has no resource list")
	}
	for i, r := range res {
		switch {
		case !slices.Contains([]string{KindDomain, KindNetwork, KindTable, KindFile, KindDir, KindInjector}, r.Kind):
			return fmt.Errorf("resource kind %q", r.Kind)
		case !slices.Contains([]string{StepIntent, StepCreated, StepRemoved}, r.Step):
			return fmt.Errorf("resource step %q", r.Step)
		case r.Name == "":
			return fmt.Errorf("%s without a name", r.Kind)
		case slices.ContainsFunc(res[:i], func(x Resource) bool { return x.Kind == r.Kind && x.Name == r.Name }):
			return fmt.Errorf("%s %s recorded twice", r.Kind, r.Name)
		}
	}
	return nil
}

// LoadState reads the builds that current and pending name, from disk only.
// A missing pointer is no build; any other problem is ErrStateUnknown.
func LoadState(stateDir string) (State, error) {
	var s State
	var err error
	if s.Current, err = loadPointer(stateDir, currentName); err != nil {
		return State{}, err
	}
	if s.Pending, err = loadPointer(stateDir, pendingName); err != nil {
		return State{}, err
	}
	// Only Publish writes current, after state.json is ready.
	if s.Current != nil && s.Current.StateFile.State != StateReady {
		return State{}, unknown("current names lab build %s, which is %s", s.Current.StateFile.BuildID, s.Current.StateFile.State)
	}
	return s, nil
}

func loadPointer(stateDir, name string) (*Attempt, error) {
	b, err := os.ReadFile(filepath.Join(stateDir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, unknown("%s: %v", name, err)
	}
	id, ok := strings.CutSuffix(string(b), "\n")
	if !ok || lab.CheckBuildID(id) != nil {
		return nil, unknown("%s holds %q, not one build ID and a newline", name, b)
	}
	a := &Attempt{stateDir: stateDir}
	if err := readJSON(filepath.Join(a.stateDir, "builds", id, stateName), &a.StateFile); err != nil {
		return nil, unknown("%s: %v", name, err)
	}
	if err := readJSON(filepath.Join(a.stateDir, "builds", id, resourceName), &a.Inventory); err != nil {
		return nil, unknown("%s: %v", name, err)
	}
	if err := checkAttempt(a.StateFile, a.Inventory, id); err != nil {
		return nil, unknown("%s: %v", name, err)
	}
	return a, nil
}

func checkAttempt(f StateFile, inv Inventory, id string) error {
	switch {
	case f.Schema != schema || inv.Schema != schema:
		return fmt.Errorf("schema %d and %d, want %d", f.Schema, inv.Schema, schema)
	case f.BuildID != id || inv.BuildID != id:
		return fmt.Errorf("state.json is of %q and resources.json of %q, not %s", f.BuildID, inv.BuildID, id)
	case f.State != StatePending && f.State != StateReady && f.State != StateFailed:
		return fmt.Errorf("state %q", f.State)
	case f.Updated.IsZero():
		return errors.New("state.json has no update time")
	case f.State == StateFailed && f.Phase == "":
		return errors.New("a failed build names no phase")
	}
	return checkResources(inv.Resources)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := decodeStrict(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// decodeStrict decodes exactly one JSON value without unknown keys.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more than one JSON value")
	}
	return nil
}

func (a *Attempt) writeJSON(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(filepath.Join(a.dir(), name), append(b, '\n'))
}

// WriteFile replaces path so that a crash or a full disk leaves the old
// file or the new one, never part of it.
func WriteFile(path string, data []byte) error { return place(path, data, os.Rename) }

// CreateFile is WriteFile for a path that must not exist.
func CreateFile(path string, data []byte) error { return place(path, data, os.Link) }

func place(path string, data []byte, move func(oldpath, newpath string) error) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = writeData(f, data)
	if err == nil {
		err = fsync(f)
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

// fsync syncs a state file or directory. Tests that read the files back
// in the same process may skip it.
var fsync = (*os.File).Sync

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = fsync(d)
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
