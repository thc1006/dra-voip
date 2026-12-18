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
	"encoding/xml"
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

// Ops, states and VM steps of a SnapshotProgress.
const (
	OpCreate = "create"
	OpRevert = "revert"

	ProgressInProgress = "in-progress"
	ProgressComplete   = "complete"

	VMPending = "pending"
	VMShutOff = "shut-off"
	VMDone    = "done"
	VMStarted = "started"
)

// SnapshotProgress is builds/<buildID>/snapshot.json (Op create) or
// revert.json (Op revert). The five VMs are not one transaction, so each
// VM's step is on disk as soon as it is taken; a rerun takes up from it.
// Generation, <buildID>/<n>, is the description of each VM's snapshot.
// Health, of snapshot.json, is the cluster's before the first shutdown.
type SnapshotProgress struct {
	Schema     int       `json:"schema"`
	BuildID    string    `json:"buildID"`
	Name       string    `json:"name"`
	Op         string    `json:"op"`
	Generation string    `json:"generation"`
	State      string    `json:"state"`
	VMs        []VMStep  `json:"vms"`
	Started    time.Time `json:"started"`
	Updated    time.Time `json:"updated"`
	Health     *Health   `json:"health,omitempty"`
}

// VMStep is how far one VM is: pending, shut-off, done or started.
type VMStep struct {
	VM   string `json:"vm"`
	Step string `json:"step"`
}

func progressFile(op string) string {
	if op == OpRevert {
		return "revert.json"
	}
	return "snapshot.json"
}

// readProgress returns the progress of op, or nil if there is none. It
// takes the lab to be G0b's.
func readProgress(stateDir, buildID, op string) (*SnapshotProgress, error) {
	var p SnapshotProgress
	err := readJSON(filepath.Join(buildDir(stateDir, buildID), progressFile(op)), &p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case p.Schema != schema || p.BuildID != buildID || p.Op != op || p.Name != lab.SnapshotName ||
		!slices.Contains([]string{ProgressInProgress, ProgressComplete}, p.State) || !strings.HasPrefix(p.Generation, buildID+"/"):
		return nil, fmt.Errorf("%s does not fit build %s", progressFile(op), buildID)
	}
	// A list that is not every lab VM in shutdown order, from a hand edit
	// or another labctl, would let a revert skip a VM.
	steps := []string{VMPending, VMShutOff, VMDone}
	if op == OpRevert {
		steps = append(steps, VMStarted)
	}
	var names []string
	for _, s := range p.VMs {
		if !slices.Contains(steps, s.Step) {
			return nil, fmt.Errorf("%s has step %q for %s", progressFile(op), s.Step, s.VM)
		}
		names = append(names, s.VM)
	}
	if want := shutdownOrder(lab.G0b()); !slices.Equal(names, want) {
		return nil, fmt.Errorf("%s lists VMs %q, want %q", progressFile(op), names, want)
	}
	return &p, nil
}

// shutdownOrder is the order the lab VMs shut down: the control plane last.
func shutdownOrder(l lab.Lab) []string {
	n := l.Names()
	slices.Reverse(n)
	return n
}

// writeProgress replaces the progress file of p.Op.
func writeProgress(stateDir string, p *SnapshotProgress) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(buildDir(stateDir, p.BuildID), progressFile(p.Op)), append(b, '\n'))
}

// SnapshotStatus is what g0run needs of build's snapshots: whether the
// base snapshot is complete and of which generation, and whether a
// snapshot or revert is half done.
type SnapshotStatus struct {
	Baseline, InProgress bool
	Generation           string
}

// ReadSnapshotStatus reads snapshot.json and revert.json of build. A file
// that cannot be read is an error, never a status.
func ReadSnapshotStatus(stateDir, buildID string) (SnapshotStatus, error) {
	var s SnapshotStatus
	for _, op := range []string{OpCreate, OpRevert} {
		p, err := readProgress(stateDir, buildID, op)
		if err != nil {
			return SnapshotStatus{}, err
		}
		switch {
		case p == nil:
		case p.State == ProgressInProgress:
			s.InProgress = true
		case op == OpCreate:
			s.Baseline, s.Generation = true, p.Generation
		}
	}
	return s, nil
}

type snapshotXML struct {
	Name        string `xml:"name"`
	Description string `xml:"description"`
	State       string `xml:"state"`
	UUID        string `xml:"domain>uuid"`
}

// baseSnapshot reads the base snapshot of domain d; nil if it has none.
func (e Env) baseSnapshot(ctx context.Context, d string) (*snapshotXML, error) {
	names, err := e.virshList(ctx, "snapshot-list", d, "--name")
	if err != nil || !slices.Contains(names, lab.SnapshotName) {
		return nil, err
	}
	out, err := e.virsh(ctx, "snapshot-dumpxml", d, lab.SnapshotName)
	if err != nil {
		return nil, err
	}
	var s snapshotXML
	if err := xml.Unmarshal(out, &s); err != nil {
		return nil, fmt.Errorf("%s: snapshot XML: %w", d, err)
	}
	return &s, nil
}

// What snapshotPreflight wants of each VM's base snapshot: none, as for a
// snapshot begun from scratch; none or one of the generation, as for one
// taken up; or one of the generation taken shut off, as for a revert.
const (
	baseNone = iota
	baseSame
	baseAll
)

// snapshotPreflight changes nothing. It wants buildID to be current or
// pending, each lab domain to carry it, its state and snapshots to be
// readable, and each base snapshot to be as mode says.
func snapshotPreflight(ctx context.Context, e Env, buildID, gen string, mode int) error {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return err
	}
	if (s.Current == nil || s.Current.StateFile.BuildID != buildID) && (s.Pending == nil || s.Pending.StateFile.BuildID != buildID) {
		return fmt.Errorf("lab build %s is neither current nor pending", buildID)
	}
	var errs []error
	for _, vm := range e.Lab.Names() {
		d := lab.DomainName(vm)
		x, err := e.virsh(ctx, "dumpxml", d)
		var m lab.LabMeta
		if err == nil {
			m, err = lab.ParseLabMetadata(x)
		}
		if err == nil && m.Build != buildID {
			err = fmt.Errorf("%s is of lab build %q, not %s", d, m.Build, buildID)
		}
		if err == nil {
			_, err = e.virsh(ctx, "domstate", d)
		}
		var snap *snapshotXML
		if err == nil {
			snap, err = e.baseSnapshot(ctx, d)
		}
		switch {
		case err != nil:
		case snap == nil && mode == baseAll:
			err = fmt.Errorf("%s has no %s", d, lab.SnapshotName)
		case snap == nil:
		case mode == baseNone || snap.Description != gen:
			err = fmt.Errorf("%s has %s of generation %q, and this one is %s; delete it with virsh snapshot-delete first", d, lab.SnapshotName, snap.Description, gen)
		case mode == baseAll && snap.State != "shutoff":
			err = fmt.Errorf("%s has %s taken %s, not shut off", d, lab.SnapshotName, snap.State)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Waits of StartAll.
const (
	bootPoll  = 5 * time.Second
	bootLimit = 10 * time.Minute
)

// poll calls f every bootPoll until it succeeds or bootLimit has passed,
// and then returns its last error.
func poll(ctx context.Context, e Env, f func() error) error {
	deadline := e.Now().Add(bootLimit)
	for {
		err := f()
		if err == nil || !e.Now().Before(deadline) {
			return err
		}
		if err := e.Sleep(ctx, bootPoll); err != nil {
			return err
		}
	}
}

// StartAll starts the lab VMs that are not running and waits for their cluster.
func StartAll(ctx context.Context, e Env) error { return startAll(ctx, e, nil) }

// startAll starts the lab VMs that are not running, control plane first,
// calling starting before each, so that a lost reply to virsh start cannot
// hide a boot. It waits for each to answer ssh, for every node to be Ready
// on a heartbeat newer than the start, for each node's container runtime
// and for the vxlan module that flannel loads and labctl check wants. Each
// wait tries every bootPoll for at most bootLimit: after a cold boot the
// API server is not up when ssh is, and kubectl wait does not wait for it.
func startAll(ctx context.Context, e Env, starting func(vm string) error) error {
	begun := e.Now()
	for _, vm := range e.Lab.Names() {
		d := lab.DomainName(vm)
		out, err := e.virsh(ctx, "domstate", d)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(out)) == "running" {
			continue
		}
		if starting != nil {
			if err := starting(vm); err != nil {
				return err
			}
		}
		if _, err := e.virsh(ctx, "start", d); err != nil {
			return err
		}
	}
	for _, v := range e.Lab.VMs {
		if err := poll(ctx, e, func() error { _, err := e.onVM(ctx, v, "true"); return err }); err != nil {
			return fmt.Errorf("%s does not answer ssh: %w", v.Name, err)
		}
	}
	cp, err := e.Lab.VM("cp")
	if err != nil {
		return err
	}
	err = poll(ctx, e, func() error {
		out, err := e.onVM(ctx, cp, "sudo", "-n", "kubectl", "--kubeconfig", "/etc/kubernetes/admin.conf", "--request-timeout=1m", "get", "nodes", "-o", "json")
		if err != nil {
			return err
		}
		return nodesReady(e.Lab, out, begun)
	})
	if err != nil {
		return fmt.Errorf("the lab nodes are not Ready within %v: %w", bootLimit, err)
	}
	for _, v := range e.Lab.VMs {
		if v.Role == lab.RoleUA {
			continue
		}
		err := poll(ctx, e, func() error {
			var info struct {
				Status struct{ Conditions []criCondition }
			}
			out, err := e.onVM(ctx, v, "sudo", "-n", "crictl", "info")
			if err == nil {
				err = json.Unmarshal(out, &info)
			}
			if err == nil && !slices.Contains(info.Status.Conditions, criCondition{"RuntimeReady", true}) {
				err = errors.New("RuntimeReady is not true")
			}
			return err
		})
		if err != nil {
			return fmt.Errorf("the container runtime of %s is not ready: %w", v.Name, err)
		}
		err = poll(ctx, e, func() error {
			out, err := e.onVM(ctx, v, "lsmod")
			if err == nil && !slices.Contains(lsmodNames(string(out)), "vxlan") {
				err = errors.New("vxlan is not loaded")
			}
			return err
		})
		if err != nil {
			return fmt.Errorf("flannel on %s: %w", v.Name, err)
		}
	}
	return nil
}

// nodesReady wants each lab node in kubectl get nodes -o json Ready, on a
// heartbeat after since: a Ready condition from before the shutdown is
// stale until the kubelet reports again.
func nodesReady(l lab.Lab, js []byte, since time.Time) error {
	var list struct {
		Items []struct {
			Metadata struct{ Name string }
			Status   struct {
				Conditions []struct {
					Type, Status      string
					LastHeartbeatTime time.Time
				}
			}
		}
	}
	if err := json.Unmarshal(js, &list); err != nil {
		return fmt.Errorf("kubectl get nodes: %w", err)
	}
	var why []string
	for _, v := range l.VMs {
		if v.Role == lab.RoleUA {
			continue
		}
		ready := false
		for _, n := range list.Items {
			for _, c := range n.Status.Conditions {
				if n.Metadata.Name == v.Name && c.Type == "Ready" && c.Status == "True" && c.LastHeartbeatTime.After(since) {
					ready = true
				}
			}
		}
		if !ready {
			why = append(why, v.Name)
		}
	}
	if len(why) > 0 {
		return fmt.Errorf("node %s not Ready since %s", strings.Join(why, ", "), since.Format(time.RFC3339))
	}
	return nil
}

// shutdownLimit is how long a VM may take to shut off.
const shutdownLimit = 300 * time.Second

// Snapshot takes the base snapshot of build buildID: it records the
// cluster's Health, shuts down the VMs one at a time, never forcing one,
// and only once all are off snapshots each, then starts the lab. A rerun after a failure takes up where it
// stopped, keeping a VM's snapshot of this generation even if the reply
// to its creation was lost. A complete base snapshot is never replaced.
func Snapshot(ctx context.Context, e Env, buildID, name string) error {
	if name != lab.SnapshotName {
		return fmt.Errorf("snapshot %q is not %s", name, lab.SnapshotName)
	}
	p, err := readProgress(e.StateDir, buildID, OpCreate)
	mode := baseSame
	switch {
	case err != nil:
		return err
	case p != nil && p.State == ProgressComplete:
		return fmt.Errorf("the base snapshot of generation %s is complete; delete it with virsh snapshot-delete and remove snapshot.json first", p.Generation)
	case p == nil:
		// From scratch, any base snapshot is an old one left behind.
		mode = baseNone
		p = &SnapshotProgress{Schema: schema, BuildID: buildID, Name: name, Op: OpCreate, Generation: buildID + "/1", State: ProgressInProgress, Started: e.Now().UTC()}
		for _, vm := range shutdownOrder(e.Lab) {
			p.VMs = append(p.VMs, VMStep{vm, VMPending})
		}
	}
	if err := snapshotPreflight(ctx, e, buildID, p.Generation, mode); err != nil {
		return err
	}
	if mode == baseNone {
		h, err := readHealth(ctx, e)
		if err != nil {
			return fmt.Errorf("the cluster's health before the snapshot: %w", err)
		}
		p.Health = &h
	}
	if err := p.save(e); err != nil {
		return err
	}
	for i := range p.VMs {
		if err := shutdown(ctx, e, p, i, "shutdown", "before-snapshot"); err != nil {
			return err
		}
	}
	for i, s := range p.VMs {
		if s.Step == VMDone {
			continue
		}
		d := lab.DomainName(s.VM)
		snap, err := e.baseSnapshot(ctx, d)
		if err == nil && snap == nil {
			_, err = e.virsh(ctx, "snapshot-create-as", "--domain", d, "--name", name, "--description", p.Generation, "--atomic")
		}
		if err == nil {
			err = keepSnapshot(ctx, e, p, s.VM)
		}
		if err != nil {
			return err
		}
		p.VMs[i].Step = VMDone
		if err := p.save(e); err != nil {
			return err
		}
	}
	// A VM done in an earlier run may have lost its snapshot since.
	for _, s := range p.VMs {
		if err := keepSnapshot(ctx, e, p, s.VM); err != nil {
			return err
		}
	}
	p.State = ProgressComplete
	if err := p.save(e); err != nil {
		return err
	}
	return StartAll(ctx, e)
}

func (p *SnapshotProgress) save(e Env) error {
	p.Updated = e.Now().UTC()
	return writeProgress(e.StateDir, p)
}

// shutdown stops VM i of p with stopDomain, then records it shut off.
func shutdown(ctx context.Context, e Env, p *SnapshotProgress, i int, verb, sub string) error {
	if err := stopDomain(ctx, e, p.BuildID, p.VMs[i].VM, verb, sub); err != nil {
		return err
	}
	if p.VMs[i].Step == VMPending {
		p.VMs[i].Step = VMShutOff
		return p.save(e)
	}
	return nil
}

// stopDomain stops vm of build buildID with virsh verb, shutdown or
// destroy, unless it is off, saving its serial logs to serial/<sub>/
// first, and waits for it.
func stopDomain(ctx context.Context, e Env, buildID, vm, verb, sub string) error {
	d := lab.DomainName(vm)
	state := func() (string, error) {
		out, err := e.virsh(ctx, "domstate", d)
		return strings.TrimSpace(string(out)), err
	}
	s, err := state()
	if err == nil && s != "shut off" {
		err = saveSerial(ctx, e, buildID, vm, sub)
		if err == nil {
			_, err = e.virsh(ctx, verb, d)
		}
		deadline := e.Now().Add(shutdownLimit)
		for err == nil && s != "shut off" {
			if !e.Now().Before(deadline) {
				return fmt.Errorf("%s did not shut off within %v of virsh %s", d, shutdownLimit, verb)
			}
			if err = e.Sleep(ctx, 2*time.Second); err == nil {
				s, err = state()
			}
		}
	}
	return err
}

// saveSerial copies vm's serial logs, the rotated ones too, to
// serial/<sub>/ in the build's evidence: the next boot overwrites them.
func saveSerial(ctx context.Context, e Env, buildID, vm, sub string) error {
	out, err := e.sudo(ctx, "ls", "-1A", "--", lab.ImageDir)
	if err != nil {
		return err
	}
	dir := filepath.Join(e.EvidenceDir, "lab-build", buildID, "serial", sub)
	for l := range strings.Lines(string(out)) {
		p := lab.ImageDir + "/" + strings.TrimSuffix(l, "\n")
		if class, rec := imageFile(e.Lab, p); class != "serial-log" || rec != lab.SerialPath(vm) {
			continue
		}
		text, err := e.sudo(ctx, "cat", "--", p)
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		if err == nil {
			err = keepNew(filepath.Join(dir, vm+".log"+strings.TrimPrefix(p, lab.SerialPath(vm))), text)
		}
		if err != nil {
			return fmt.Errorf("saving the serial log of %s: %w", vm, err)
		}
	}
	return nil
}

// keepNew writes data to path, or to path.again-<n> with the first free
// n: a taken-up revert keeps the logs of its earlier boots.
func keepNew(path string, data []byte) error {
	p := path
	for n := 1; ; n++ {
		err := createFile(p, data)
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		p = fmt.Sprintf("%s.again-%d", path, n)
	}
}

// keepSnapshot reads vm's base snapshot back, wants it of p's generation,
// taken shut off and of the lab UUID, and keeps its XML in the evidence.
func keepSnapshot(ctx context.Context, e Env, p *SnapshotProgress, vm string) error {
	d := lab.DomainName(vm)
	out, err := e.virsh(ctx, "snapshot-dumpxml", d, lab.SnapshotName)
	var s snapshotXML
	if err == nil {
		err = xml.Unmarshal(out, &s)
	}
	u, _ := lab.VMUUID(vm)
	if err == nil && (s.Description != p.Generation || s.State != "shutoff" || s.UUID != u) {
		err = fmt.Errorf("%s has %s of generation %q, state %q, UUID %q; want %s, shutoff, %s", d, lab.SnapshotName, s.Description, s.State, s.UUID, p.Generation, u)
	}
	dir := filepath.Join(e.EvidenceDir, "lab-build", p.BuildID, "snapshot")
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		err = writeFile(filepath.Join(dir, vm+".xml"), out)
	}
	return err
}
