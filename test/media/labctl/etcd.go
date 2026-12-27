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
	"errors"
	"fmt"
	"slices"
	"time"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// EtcdStep is a step on a snapshot of cp's etcd: its op (snapshot or
// restore), the times around hack/lab/vm/etcd.sh on cp, and what etcdutl
// says of the snapshot, such as its revision, hash and etcd version.
type EtcdStep struct {
	Name     string          `json:"name"`
	Op       string          `json:"op"`
	Snapshot json.RawMessage `json:"snapshot,omitempty"`
	Started  time.Time       `json:"started"`
	Ended    time.Time       `json:"ended"`
}

// Etcd saves the etcd of build buildID's cp as snapshot name, or restores
// it from that, as op says. A restore marks the build for a revert before
// it acts.
func Etcd(ctx context.Context, e Env, buildID, op, name string) (EtcdStep, error) {
	if !workerSnapshotName.MatchString(name) {
		return EtcdStep{}, fmt.Errorf("snapshot name %q is not %s", name, workerSnapshotName)
	}
	i := slices.IndexFunc(e.Lab.VMs, func(v lab.VM) bool { return v.Role == lab.RoleControlPlane })
	if i < 0 {
		return EtcdStep{}, errors.New("the lab has no control plane VM")
	}
	cp := e.Lab.VMs[i]
	if _, err := buildDomain(ctx, e, buildID, cp.Name); err != nil {
		return EtcdStep{}, err
	}
	script, err := labfiles.Files.ReadFile("vm/etcd.sh")
	if err != nil {
		return EtcdStep{}, err
	}
	argv, err := e.SSH.Argv(cp.Mgmt, []string{"sudo", "-n", "bash", "-s", "--", op, name})
	if err == nil && op == "restore" {
		err = markChange(e, buildID, "etcd-restore", cp.Name, name)
	}
	if err != nil {
		return EtcdStep{}, err
	}
	st := EtcdStep{Name: name, Op: op, Started: e.Now().UTC()}
	out, _, err := e.Exec(ctx, argv, script)
	st.Ended = e.Now().UTC()
	if err != nil {
		return st, fmt.Errorf("etcd %s %s on %s: %w", op, name, cp.Name, err)
	}
	if err := json.Unmarshal(out, &st.Snapshot); err != nil {
		return st, fmt.Errorf("etcd %s %s: status %q: %w", op, name, out, err)
	}
	return st, nil
}
