//go:build e2e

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

package g1

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d05Variants are D05's variants.
var d05Variants = []string{"claim-deleted", "relay-alive"}

// d05 runs a variant of D05 on the first worker, whose record has two
// blocks: relay-1 and relay-2 run there and relay-1's claim is
// unprepared. In claim-deleted relay-1's Pod is deleted with force while
// kubelet there is frozen, so that the API deletes its claim before
// kubelet unprepares it. In
// relay-alive the Unprepare goes to dra-voip-node's plugin socket while
// relay-1 runs, and relay-1's Pod is deleted after.
func (k *caseRun) d05(variant string) []Observation {
	node := k.c.Workers[0]
	record := k.twoBlocks(node)
	if _, ok := kind.WaitFor(120*time.Second, func() bool {
		mine, _ := k.devices(node, false)
		other, _ := k.devices(k.c.Workers[1], false)
		return len(mine) == 2 && len(other) == 1
	}); !ok {
		k.t.Fatalf("%s did not publish two devices without a taint in 120 s", node)
	}
	var rl [2]Relay
	for i, r := range []struct{ ns, name string }{{"voip-ns1", "relay-1"}, {"voip-ns2", "relay-2"}} {
		k.add(r.ns, r.name, node)
		if _, ok := kind.WaitFor(300*time.Second, func() bool { rl[i], _ = k.relay(r.ns, r.name); return ready(rl[i].Pod) }); !ok {
			k.snapshot("1-not-ready")
			k.logs()
			k.t.Fatalf("%s was not Ready in 300 s", r.name)
		}
	}
	// Decision 11 gives a new taint 10 s to reach the slice, and a round
	// between relay-2's Prepare and AuthorizeStart publishes Prepared;
	// measured before Starting, relay-2's device would change by its own
	// taint.
	block := rl[1].Claim.Status.Allocation.Devices.Results[0].Device
	kind.WaitFor(15*time.Second, func() bool { return k.taint(node, block) == "Starting" })
	k.snapshot("1-running")
	u := Unprepared{Variant: variant, UID: string(rl[0].Claim.UID), Other: string(rl[1].Claim.UID)}
	uids := []string{u.UID, u.Other}
	u.Before = k.measure(node, record, "before", uids)
	if variant == "claim-deleted" {
		u.Deleted = k.deleteFrozen(node, rl[0])
		spec := path.Join(files.CDIDir, files.CDIFileName(u.UID))
		var specErr error
		kind.WaitFor(300*time.Second, func() bool {
			ok, err := k.absent(node, spec)
			specErr = err
			return ok
		})
		k.saveWaitError("wait-spec", specErr)
		// Unprepare removes the spec before it clears the holder.
		kind.WaitFor(60*time.Second, func() bool { return k.seen(node, "unprepare-result", u.UID, false) })
		u.Steps = []Held{k.measure(node, record, "after", uids)}
	} else {
		u.Alive, u.Ended, u.Steps, u.Unseen = k.unprepareAlive(node, record, rl[0], uids)
	}
	u.Last = time.Now()
	k.snapshot("2-unprepared")
	if !k.seen(node, "unprepare-result", u.UID, false) {
		k.waitRecord(node, u.Last)
	}
	u.Record = k.logs()[node]
	if variant == "claim-deleted" {
		return []Observation{OwnEffects(u)}
	}
	return []Observation{OwnEffects(u), ConfigKept(u)}
}

// deleteFrozen freezes kubelet on node, deletes r's Pod with force,
// waits up to 30 s, well within the node monitor grace period, for the
// API to delete r's claim and thaws kubelet. It returns when it first
// saw the claim gone, or the zero time.
func (k *caseRun) deleteFrozen(node string, r Relay) time.Time {
	if _, err := k.c.Exec(node, "systemctl", "kill", "--signal", "STOP", "kubelet"); err != nil {
		k.t.Fatal(err)
	}
	defer func() {
		if _, err := k.c.Exec(node, "systemctl", "kill", "--signal", "CONT", "kubelet"); err != nil {
			k.t.Fatal(err)
		}
	}()
	if _, err := k.c.Kubectl("delete", "-n", r.Pod.Namespace, "pod", r.Pod.Name, "--grace-period=0", "--force"); err != nil {
		k.t.Fatal(err)
	}
	var at time.Time
	kind.WaitFor(30*time.Second, func() bool {
		_, err := k.c.Kubectl("get", "-n", r.Claim.Namespace, "resourceclaim", r.Claim.Name)
		if ok, _ := gone(err, r.Claim.Name); ok {
			at = time.Now()
		}
		return !at.IsZero()
	})
	k.save("claim-gone", "harness-log", "claim-gone.txt", []byte(at.UTC().Format(time.RFC3339Nano)+"\n"))
	return at
}

func (k *caseRun) saveWaitError(id runjson.ID, err error) {
	if err := k.r.SaveWaitError(k.dir, id, err); err != nil {
		k.t.Fatal(err)
	}
}

// unprepareAlive sends the Unprepare of r's claim to dra-voip-node's
// plugin socket on node while r runs, measures node, deletes r and
// measures node again once r has ended and its config directory is gone,
// or 180 s later. alive is whether r's container ran, the same one,
// until the first measure; ended whether r's Pod was gone in 300 s, and
// unseen why its end was not seen.
func (k *caseRun) unprepareAlive(node, record string, r Relay, uids []string) (alive, ended bool, steps []Held, unseen error) {
	running := func(p corev1.Pod) string {
		for _, s := range p.Status.ContainerStatuses {
			if s.Name == "relay" && s.State.Running != nil {
				return s.ContainerID
			}
		}
		return ""
	}
	id := running(r.Pod)
	k.installPrepare(node)
	b, err := k.c.Exec(node, "timeout", "60", "dravoip-prepare", "-unprepare", "-namespace", r.Claim.Namespace, "-name", r.Claim.Name, "-uid", string(r.Claim.UID))
	if err != nil {
		k.t.Log(err)
	}
	k.save("unprepare", "component-log", "unprepare.json", b)
	steps = append(steps, k.measure(node, record, "relay-alive", uids))
	var p corev1.Pod
	alive = id != "" && k.get(&p, "-n", r.Pod.Namespace, "pod", r.Pod.Name) == nil && running(p) == id
	if _, err := k.c.Kubectl("delete", "-n", r.Pod.Namespace, "pod", r.Pod.Name, "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	var endErr, dirErr error
	_, ended = kind.WaitFor(300*time.Second, func() bool {
		ok, err := gone(k.get(&p, "-n", r.Pod.Namespace, "pod", r.Pod.Name), r.Pod.Name)
		endErr = err
		return ok
	})
	dir := path.Join(files.ClaimsDir, string(r.Claim.UID))
	kind.WaitFor(180*time.Second, func() bool {
		ok, err := k.absent(node, dir)
		dirErr = err
		return ok
	})
	k.saveWaitError("wait-config-dir", dirErr)
	return alive, ended, append(steps, k.measure(node, record, "after", uids)), endErr
}

// absent reports whether nothing is at p on node; an error says it could
// not look.
func (k *caseRun) absent(node, p string) (bool, error) {
	return testedAbsent(k.c.Exec(node, "sh", "-c", `test -e "$1" || echo absent`, "sh", p))
}

// twoBlocks applies the inventory with a second block, after NextBlock,
// in the record of node, installs the nft counters of that record on
// node and returns its name.
func (k *caseRun) twoBlocks(node string) string {
	b, err := os.ReadFile(k.c.Manifests)
	if err != nil {
		k.t.Fatal(err)
	}
	var eos []v1alpha1.EndpointOwnership
	for doc := range strings.SplitSeq(string(b), "---\n") {
		var eo v1alpha1.EndpointOwnership
		if err := yaml.Unmarshal([]byte(doc), &eo); err != nil {
			k.t.Fatal(err)
		}
		if eo.Name != "" {
			eos = append(eos, eo)
		}
	}
	i := slices.IndexFunc(eos, func(eo v1alpha1.EndpointOwnership) bool {
		o := eo.Spec.Owners
		return len(o) > 0 && o[len(o)-1].NodeName == node
	})
	if i < 0 {
		k.t.Fatalf("no record is owned by %s", node)
	}
	next, err := NextBlock(eos[i], eos)
	if err != nil {
		k.t.Fatal(err)
	}
	eos[i].Spec.Blocks = append(eos[i].Spec.Blocks, next)
	var out []byte
	for _, eo := range eos {
		y, err := yaml.Marshal(eo)
		if err != nil {
			k.t.Fatal(err)
		}
		out = append(append(out, "---\n"...), y...)
	}
	k.save("manifests", "api-snapshot", "manifests.yaml", out)
	file := filepath.Join(k.dir, "manifests.yaml")
	if _, err := kind.Command(k.c.Root, "hack/kind/nft.sh", node, file); err != nil {
		k.t.Fatal(err)
	}
	if _, err := k.c.Kubectl("apply", "-f", file); err != nil {
		k.t.Fatal(err)
	}
	return eos[i].Name
}

// devices returns the devices of dra.voip that node publishes, only
// those without a taint unless all, and the slices it read them from.
func (k *caseRun) devices(node string, all bool) ([]resourceapi.Device, []byte) {
	b, err := k.c.Kubectl("get", "resourceslices", "-o", "json")
	var list resourceapi.ResourceSliceList
	if err != nil || json.Unmarshal(b, &list) != nil {
		return nil, b
	}
	var out []resourceapi.Device
	for _, s := range list.Items {
		for _, d := range s.Spec.Devices {
			if s.Spec.Driver == "dra.voip" && s.Spec.NodeName != nil && *s.Spec.NodeName == node && (all || len(d.Taints) == 0) {
				out = append(out, d)
			}
		}
	}
	return out, b
}

// measure returns what node holds at step for the claims uids in its
// files, in its state.db for record (with every open grant intent) and in
// its slices, and saves what it read.
func (k *caseRun) measure(node, record, step string, uids []string) Held {
	h := Held{Files: map[string]string{}, Granted: map[string]state.ClaimEntry{}, Revoked: map[string]state.ClaimEntry{},
		Grants: map[string]state.Intent{}, Blocks: map[string]state.BlockRecord{}, Devices: map[string]string{}}
	out, err := k.c.Exec(node, "sh", "-c", fileSums, "sh", files.CDIDir, files.ClaimsDir)
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("files-"+step), "cdi-spec", "files-"+step+".txt", out)
	for l := range strings.Lines(string(out)) {
		if sum, p, ok := strings.Cut(strings.TrimSpace(l), "  "); ok {
			h.Files[p] = sum
		}
	}
	db := k.stateDB(node, step)
	err = state.View(db, func(tx *state.LocalTx) error {
		blocks, err := tx.Blocks(record)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			h.Blocks[b.Name] = b.BlockRecord
		}
		intents, err := tx.Intents(record)
		if err != nil {
			return err
		}
		for _, in := range intents {
			abandoned, err := tx.Abandoned(record, in.TxnID)
			if err != nil {
				return err
			}
			if in.Kind == state.IntentGrant && !abandoned {
				h.Grants[in.Body.ClaimUID] = in.Intent
			}
		}
		for _, uid := range uids {
			for bucket, m := range map[state.ClaimBucket]map[string]state.ClaimEntry{state.Granted: h.Granted, state.Revoked: h.Revoked} {
				e, ok, err := tx.Claim(bucket, uid)
				if err != nil {
					return err
				}
				if ok {
					m[uid] = e
				}
			}
		}
		return nil
	})
	if err := errors.Join(err, db.Close()); err != nil {
		k.t.Fatal(err)
	}
	devices, b := k.devices(node, true)
	k.save(runjson.ID("slices-"+step), "api-snapshot", "slices-"+step+".json", b)
	for _, d := range devices {
		b, err := json.Marshal(d)
		if err != nil {
			k.t.Fatal(err)
		}
		h.Devices[d.Name] = string(b)
	}
	return h
}
