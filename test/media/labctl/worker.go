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
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// WorkerStep is a step on a snapshot of one lab worker: its op
// (snapshot, revert or delete), the times around its virsh call, and the
// snapshot's state as libvirt keeps it, running with memory or shutoff.
type WorkerStep struct {
	VM      string    `json:"vm"`
	Name    string    `json:"name"`
	Op      string    `json:"op"`
	State   string    `json:"state,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
}

var workerSnapshotName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// workerDomain returns the domain of lab worker vm of build buildID. cp,
// which holds etcd, the UAs, the base snapshot's name and a domain of
// another build are refused.
func workerDomain(ctx context.Context, e Env, buildID, vm, name string) (string, error) {
	v, err := e.Lab.VM(vm)
	switch {
	case err != nil:
		return "", err
	case v.Role != lab.RoleWorker:
		return "", fmt.Errorf("%s is a %s VM: only a worker has snapshots of its own", vm, v.Role)
	case name == lab.SnapshotName || !workerSnapshotName.MatchString(name):
		return "", fmt.Errorf("snapshot name %q is %s or not %s", name, lab.SnapshotName, workerSnapshotName)
	}
	return buildDomain(ctx, e, buildID, vm)
}

// buildDomain returns the domain of lab VM vm and refuses one that is not
// of build buildID.
func buildDomain(ctx context.Context, e Env, buildID, vm string) (string, error) {
	d := lab.DomainName(vm)
	x, err := e.virsh(ctx, "dumpxml", d)
	var m lab.LabMeta
	if err == nil {
		m, err = lab.ParseLabMetadata(x)
	}
	if err == nil && m.Build != buildID {
		err = fmt.Errorf("%s is of lab build %q, not %s", d, m.Build, buildID)
	}
	if err != nil {
		return "", err
	}
	return d, nil
}

// markChange marks build buildID for a revert, for reason, before a step
// takes VM vm off its base state, unless a mark is there already: G0b's
// runs start only on a lab at base.
func markChange(e Env, buildID, reason, vm, name string) error {
	n, err := ReadNeedsRevert(e.StateDir, buildID)
	if err != nil || n != nil {
		return err
	}
	return MarkNeedsRevert(e.StateDir, buildID, NeedsRevert{Schema: schema, RunID: reason + " " + vm + " " + name,
		Reason: reason, At: e.Now().UTC()})
}

// WorkerSnapshot takes snapshot name of lab worker vm of build buildID:
// with memory, while it runs, or else of its disk alone, shut down first
// and started again after, also when the shutdown or snapshot failed.
func WorkerSnapshot(ctx context.Context, e Env, buildID, vm, name string, memory bool) (WorkerStep, error) {
	d, err := workerDomain(ctx, e, buildID, vm, name)
	if err != nil {
		return WorkerStep{}, err
	}
	if !memory {
		if err := markChange(e, buildID, "worker-snapshot", vm, name); err != nil {
			return WorkerStep{}, err
		}
		if err := stopDomain(ctx, e, buildID, vm, "shutdown", "worker-snapshot/"+name); err != nil {
			// A shutdown past its limit or a cancel may still end the worker.
			return WorkerStep{}, errors.Join(err, startShutOff(ctx, e, d))
		}
	}
	st := WorkerStep{VM: vm, Name: name, Op: "snapshot", Started: e.Now().UTC()}
	_, err = e.virsh(ctx, "snapshot-create-as", "--domain", d, "--name", name, "--description", "worker snapshot of "+vm, "--atomic")
	st.Ended = e.Now().UTC()
	if err == nil {
		st.State, err = workerSnapshotState(ctx, e, d, name)
	}
	want := "shutoff"
	if memory {
		want = "running"
	}
	if err == nil && st.State != want {
		err = fmt.Errorf("%s has snapshot %s taken %s, not %s", d, name, st.State, want)
	}
	if !memory {
		err = errors.Join(err, startShutOff(ctx, e, d))
	}
	return st, err
}

// restartLimit bounds the start of a worker after a failed or canceled step.
const restartLimit = 2 * time.Minute

// startShutOff starts domain d if it is shut off, also when ctx is
// canceled, within restartLimit.
func startShutOff(ctx context.Context, e Env, d string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartLimit)
	defer cancel()
	out, err := e.virsh(ctx, "domstate", d)
	if err != nil || strings.TrimSpace(string(out)) != "shut off" {
		return err
	}
	_, err = e.virsh(ctx, "start", d)
	return err
}

// WorkerRevert reverts lab worker vm of build buildID to its snapshot
// name, saving its serial log first, and reads back that it runs on it: a
// disk snapshot boots, one with memory resumes.
func WorkerRevert(ctx context.Context, e Env, buildID, vm, name string) (WorkerStep, error) {
	d, err := workerDomain(ctx, e, buildID, vm, name)
	if err != nil {
		return WorkerStep{}, err
	}
	state, err := workerSnapshotState(ctx, e, d, name)
	if err == nil && state != "shutoff" && state != "running" {
		err = fmt.Errorf("%s has snapshot %s taken %s; only one taken shutoff or running is reverted", d, name, state)
	}
	if err == nil {
		err = markChange(e, buildID, "worker-snapshot", vm, name)
	}
	if err == nil {
		err = saveSerial(ctx, e, buildID, vm, "worker-revert/"+name)
	}
	if err != nil {
		return WorkerStep{}, err
	}
	st := WorkerStep{VM: vm, Name: name, Op: "revert", State: state, Started: e.Now().UTC()}
	_, err = e.virsh(ctx, "snapshot-revert", d, name)
	st.Ended = e.Now().UTC()
	if err == nil && state == "shutoff" {
		_, err = e.virsh(ctx, "start", d)
	}
	var out []byte
	var cur []string
	if err == nil {
		out, err = e.virsh(ctx, "domstate", d)
	}
	if err == nil {
		cur, err = e.virshList(ctx, "snapshot-current", d, "--name")
	}
	if on := strings.TrimSpace(string(out)); err == nil && (on != "running" || !slices.Equal(cur, []string{name})) {
		err = fmt.Errorf("%s is %q on snapshot %q after the revert, not running on %s", d, on, cur, name)
	}
	return st, err
}

// workerSnapshotState reads the state snapshot name of domain d was taken in.
func workerSnapshotState(ctx context.Context, e Env, d, name string) (string, error) {
	out, err := e.virsh(ctx, "snapshot-dumpxml", d, name)
	var s snapshotXML
	if err == nil {
		err = xml.Unmarshal(out, &s)
	}
	return s.State, err
}

// DeleteWorkerSnapshot deletes snapshot name of lab worker vm of build
// buildID and reads back that it is gone.
func DeleteWorkerSnapshot(ctx context.Context, e Env, buildID, vm, name string) (WorkerStep, error) {
	d, err := workerDomain(ctx, e, buildID, vm, name)
	if err != nil {
		return WorkerStep{}, err
	}
	st := WorkerStep{VM: vm, Name: name, Op: "delete", Started: e.Now().UTC()}
	_, err = e.virsh(ctx, "snapshot-delete", d, name)
	st.Ended = e.Now().UTC()
	var names []string
	if err == nil {
		names, err = e.virshList(ctx, "snapshot-list", d, "--name")
	}
	if err == nil && slices.Contains(names, name) {
		err = fmt.Errorf("%s still has snapshot %s after its delete", d, name)
	}
	return st, err
}
