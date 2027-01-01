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

// Package substrate drives voice-worker Actors of Agent Substrate through
// its command line, kubectl-ate.
package substrate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"time"
)

// States and snapshot fidelities of ateapi.v1.Actor.
const (
	Running   = "ACTOR_STATE_RUNNING"
	Suspended = "ACTOR_STATE_SUSPENDED"
	Crashed   = "ACTOR_STATE_CRASHED"
	Memory    = "SNAPSHOT_FIDELITY_MEMORY"
	Volumes   = "SNAPSHOT_FIDELITY_VOLUMES"
	RootFS    = "SNAPSHOT_FIDELITY_ROOTFS"
)

var (
	label = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	uuid  = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
)

// Client runs kubectl-ate on the Actors of one atespace that one WorkerPool
// hosts. The command takes Actors by name only, so nothing else may change
// them.
type Client struct {
	Binary    string // kubectl-ate on the PATH if empty
	Atespace  string
	Namespace string // of the WorkerPool
	Pool      string
	Runtime   string // gvisor or microvm

	output func(context.Context, ...string) ([]byte, error) // replaces the command in tests
}

// Actor is the part of ateapi.v1.Actor the experiment compares. The worker
// fields are set while it runs, the snapshot ones when its last suspend left
// a complete snapshot.
type Actor struct {
	Atespace, Name, UID, Template, State            string
	Version                                         int64
	WorkerUID, Activation, Pool, Namespace, Runtime string
	Generation                                      int
	Snapshot, Fidelity                              string
}

type sandbox struct{ SandboxClass string }

type assignment struct {
	WorkerNamespace, WorkerPool, WorkerPodUID, ActorActivationUID string
	SandboxRuntime                                                sandbox
}

type snapshot struct {
	UUID, Owner, Fidelity string
	Generation            int
	DurableSnapshot       struct{ State string }
	SandboxRuntime        sandbox
}

// message is the JSON of ateapi.v1.Actor, where an int64 is a string.
type message struct {
	Metadata struct {
		Name, UID, Atespace, DeleteTime string
		Version                         json.Number
	}
	ActorTemplate struct{ Name, Atespace string }
	Status        struct {
		State                  string
		LastAssignedGeneration int
		WorkerAssignment       *assignment
		Snapshots              []snapshot
	}
}

func (c Client) parse(name string, b []byte) (Actor, error) {
	var raw message
	if err := json.Unmarshal(b, &raw); err != nil {
		return Actor{}, fmt.Errorf("decode Actor: %w", err)
	}
	m, s, tmpl := raw.Metadata, raw.Status, raw.ActorTemplate
	version, err := m.Version.Int64()
	if err != nil || version <= 0 || !uuid.MatchString(m.UID) || s.LastAssignedGeneration < 0 {
		return Actor{}, errors.New("no usable version, UID or generation in the Actor")
	}
	if m.Name != name || m.Atespace != c.Atespace || tmpl.Atespace != c.Atespace || !label.MatchString(tmpl.Name) {
		return Actor{}, fmt.Errorf("got Actor %s/%s of template %s/%s, want %s/%s", m.Atespace, m.Name, tmpl.Atespace, tmpl.Name, c.Atespace, name)
	}
	if m.DeleteTime != "" {
		return Actor{}, errors.New("the Actor is being deleted")
	}
	a := Actor{Atespace: m.Atespace, Name: name, UID: m.UID, Template: tmpl.Name,
		Version: version, State: s.State, Generation: s.LastAssignedGeneration}
	w := s.WorkerAssignment
	switch s.State {
	case Running:
		if err := c.checkWorker(w); err != nil {
			return Actor{}, err
		}
		a.WorkerUID, a.Activation = w.WorkerPodUID, w.ActorActivationUID
		a.Pool, a.Namespace, a.Runtime = w.WorkerPool, w.WorkerNamespace, w.SandboxRuntime.SandboxClass
	case Suspended, Crashed:
		if w != nil {
			return Actor{}, fmt.Errorf("actor in state %s still has a worker", s.State)
		}
	default:
		return Actor{}, fmt.Errorf("actor state %q is not stable", s.State)
	}
	a.Snapshot, a.Fidelity, err = c.ownSnapshot(s.Snapshots, a.Generation)
	return a, err
}

func (c Client) checkWorker(w *assignment) error {
	if w == nil || !uuid.MatchString(w.ActorActivationUID) || !uuid.MatchString(w.WorkerPodUID) {
		return errors.New("running Actor without an activation or a worker")
	}
	if w.WorkerNamespace != c.Namespace || w.WorkerPool != c.Pool || w.SandboxRuntime.SandboxClass != c.Runtime {
		return fmt.Errorf("actor runs on %s/%s under %q, want %s/%s under %q",
			w.WorkerNamespace, w.WorkerPool, w.SandboxRuntime.SandboxClass, c.Namespace, c.Pool, c.Runtime)
	}
	return nil
}

// ownSnapshot returns the snapshot of generation gen that the Actor owns, or
// nothing while that one is not complete in storage.
func (c Client) ownSnapshot(all []snapshot, gen int) (id, fidelity string, err error) {
	seen := false
	for _, s := range all {
		if s.Owner != "SNAPSHOT_OWNER_ACTOR" || s.Generation != gen {
			continue
		}
		if seen {
			return "", "", fmt.Errorf("two snapshots of generation %d", gen)
		}
		seen = true
		complete := s.DurableSnapshot.State == "SNAPSHOT_STORAGE_STATE_COMPLETED"
		known := s.Fidelity == Memory || s.Fidelity == RootFS || s.Fidelity == Volumes
		if gen > 0 && complete && known && s.SandboxRuntime.SandboxClass == c.Runtime && label.MatchString(s.UUID) {
			id, fidelity = s.UUID, s.Fidelity
		}
	}
	return id, fidelity, nil
}

func (c Client) validate(name string) error {
	if c.Runtime != "gvisor" && c.Runtime != "microvm" {
		return fmt.Errorf("runtime %q is neither gvisor nor microvm", c.Runtime)
	}
	for _, v := range []string{name, c.Atespace, c.Namespace, c.Pool} {
		if !label.MatchString(v) {
			return fmt.Errorf("%q is not a DNS label", v)
		}
	}
	return nil
}

func (c Client) binary() string { return cmp.Or(c.Binary, "kubectl-ate") }

func (c Client) call(ctx context.Context, verb, name string, flags ...string) (Actor, error) {
	if err := c.validate(name); err != nil {
		return Actor{}, err
	}
	run := c.output
	if run == nil {
		run = func(ctx context.Context, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, c.binary(), args...)
			cmd.WaitDelay = 3 * time.Second
			out, err := cmd.Output()
			if e, ok := errors.AsType[*exec.ExitError](err); ok {
				err = fmt.Errorf("%w: %.500q", err, e.Stderr)
			}
			return out, err
		}
	}
	out, err := run(ctx, append([]string{verb, "actor", name, "-a", c.Atespace, "-o", "json"}, flags...)...)
	if err != nil {
		return Actor{}, fmt.Errorf("%s actor %s: %w", verb, name, err)
	}
	return c.parse(name, out)
}

// Get reads the Actor name.
func (c Client) Get(ctx context.Context, name string) (Actor, error) {
	return c.call(ctx, "get", name)
}
