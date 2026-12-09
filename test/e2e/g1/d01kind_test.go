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
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d01Variants are D01's variants. Only grpc-replay is run so far.
var d01Variants = []string{"reply-timeout", "grpc-replay", "sandbox-recreate"}

// d01 runs D01's grpc-replay on a cluster of its own: relay-1 runs on
// the first worker, and its claim is prepared twice more through
// dra-voip-node's plugin socket on that node.
func d01(t *testing.T, root, dir string, imgs []string, r0 runjson.Run) VariantRun {
	r := VariantRun{Run: r0}
	r.RunID, r.Start = runjson.RunID(g0a.NewRunID()), time.Now().UTC()
	head, err := command(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	r.Commits.Test = runjson.Commit(strings.TrimSpace(string(head)))
	r.Commits.Analyzer = r.Commits.Test
	k := &caseRun{t: t, c: newCluster(t, root, filepath.Join(dir, "cluster"), imgs), r: &r, dir: dir}
	worker := k.c.workers[0]
	if _, err := k.c.kubectl("apply", "-f", k.c.manifests); err != nil {
		t.Fatal(err)
	}
	if _, ok := waitFor(120*time.Second, k.published); !ok {
		t.Fatal("the workers did not publish their devices in 120 s")
	}
	if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	k.add("voip-ns1", "relay-1", worker)
	var rl Relay
	if _, ok := waitFor(300*time.Second, func() bool { rl, _ = k.relay("voip-ns1", "relay-1"); return ready(rl.Pod) }); !ok {
		t.Fatal("relay-1 was not Ready in 300 s")
	}
	k.snapshot("1-running")
	retry := Retry{UID: string(rl.Claim.UID)}
	paths := []string{path.Join(files.CDIDir, files.CDIFileName(retry.UID)), path.Join(files.ClaimsDir, retry.UID, files.EndpointName)}
	retry.Granted[0], retry.Generation[0], retry.FilesBefore = k.held(worker, paths, "before")
	retry.Replies = k.replay(worker, rl.Claim)
	retry.Granted[1], retry.Generation[1], retry.FilesAfter = k.held(worker, paths, "after")
	b, err := command(root, "podman", "exec", worker, "cat", "/var/lib/kubelet/dra_manager_state")
	if err != nil {
		t.Fatal(err)
	}
	k.save("kubelet-dra-checkpoint", "component-log", "kubelet-dra-checkpoint.json", b)
	retry.Checkpoint = checkpointCDI(b, retry.UID)
	k.snapshot("2-prepared-again")
	k.logs()
	r.Observations = SameUID(retry)
	r.End = time.Now().UTC()
	r.Judge()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	return r
}

// replay sends the NodePrepareResources of claim twice to dra-voip-node's
// plugin socket on node, with hack/demo/prepare built static and copied
// there, and returns the replies.
func (k *caseRun) replay(node string, claim resourceapi.ResourceClaim) [][]byte {
	tool := filepath.Join(k.dir, "prepare")
	if _, err := command(k.c.root, "env", "CGO_ENABLED=0", "go", "build", "-o", tool, "./hack/demo/prepare"); err != nil {
		k.t.Fatal(err)
	}
	if _, err := command(k.c.root, "podman", "cp", tool, node+":/usr/local/bin/dravoip-prepare"); err != nil {
		k.t.Fatal(err)
	}
	var replies [][]byte
	for i := range 2 {
		b, err := command(k.c.root, "podman", "exec", node, "timeout", "60", "dravoip-prepare",
			"-namespace", "voip-ns1", "-name", claim.Name, "-uid", string(claim.UID))
		if err != nil {
			k.t.Log(err)
		}
		k.save(runjson.ID(fmt.Sprintf("prepare-%d", i+1)), "component-log", fmt.Sprintf("prepare-%d.json", i+1), b)
		replies = append(replies, b)
	}
	return replies
}

// held returns, on node, the keys of claims.granted in state.db, the
// status.generation of node's record, 0 without one, and the SHA-256 of
// each of paths.
func (k *caseRun) held(node string, paths []string, step string) (granted, generation int64, sums map[string]string) {
	db, err := command(k.c.root, "podman", "exec", node, "cat", "/var/lib/dra-voip/state.db")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("state-db-"+step), "state-db", "state-"+step+".db", db)
	bdb, err := bolt.Open(filepath.Join(k.dir, "state-"+step+".db"), 0o600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		k.t.Fatal(err)
	}
	err = bdb.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("claims.granted"))
		if b == nil {
			return fmt.Errorf("state.db of %s has no claims.granted", node)
		}
		granted = int64(b.Stats().KeyN)
		return nil
	})
	if err := errors.Join(err, bdb.Close()); err != nil {
		k.t.Fatal(err)
	}
	var eos v1alpha1.EndpointOwnershipList
	if err := k.get(&eos, "endpointownerships"); err != nil {
		k.t.Fatal(err)
	}
	for _, eo := range eos.Items {
		if o := eo.Spec.Owners; len(o) > 0 && o[len(o)-1].NodeName == node {
			generation = eo.Status.Generation
		}
	}
	out, err := command(k.c.root, "podman", append([]string{"exec", node, "sha256sum"}, paths...)...)
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("claim-files-"+step), "cdi-spec", "claim-files-"+step+".txt", out)
	sums = map[string]string{}
	for l := range strings.Lines(string(out)) {
		if sum, p, ok := strings.Cut(strings.TrimSpace(l), "  "); ok {
			sums[p] = sum
		}
	}
	return granted, generation, sums
}

// checkpointCDI returns the CDI ID that kubelet's DRA checkpoint holds
// for claim uid of dra.voip, or "".
func checkpointCDI(b []byte, uid string) string {
	var cp struct{ Data string }
	var data struct {
		ClaimInfoStateList []struct {
			ClaimUID    string
			DriverState map[string]struct {
				Devices []struct{ CDIDeviceIDs []string }
			}
		}
	}
	if json.Unmarshal(b, &cp) != nil || json.Unmarshal([]byte(cp.Data), &data) != nil {
		return ""
	}
	for _, c := range data.ClaimInfoStateList {
		if d := c.DriverState["dra.voip"].Devices; c.ClaimUID == uid && len(d) == 1 && len(d[0].CDIDeviceIDs) == 1 {
			return d[0].CDIDeviceIDs[0]
		}
	}
	return ""
}
