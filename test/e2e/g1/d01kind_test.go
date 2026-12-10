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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d01Variants are D01's variants.
var d01Variants = []string{"reply-timeout", "grpc-replay", "sandbox-recreate"}

// d01 runs a variant of D01. In grpc-replay relay-1 runs on the first
// worker, and its claim is prepared twice more through dra-voip-node's
// plugin socket on that node. In sandbox-recreate a Pod that only sleeps
// runs there instead, and kubelet prepares its claim again when it makes
// the Pod's sandbox anew.
func (k *caseRun) d01(variant string) []Observation {
	worker := k.c.workers[0]
	k.inventory()
	name := "relay-1"
	if variant == "sandbox-recreate" {
		name = "sleeper"
		k.sleeper(worker, k.c.images[3], false)
	} else {
		if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", "voip-ns1"); err != nil {
			k.t.Fatal(err)
		}
		k.add("voip-ns1", name, worker)
	}
	var rl Relay
	if _, ok := waitFor(300*time.Second, func() bool { rl, _ = k.relay("voip-ns1", name); return ready(rl.Pod) }); !ok {
		k.snapshot("1-not-ready")
		k.logs()
		k.t.Fatalf("%s was not Ready in 300 s", name)
	}
	k.snapshot("1-running")
	retry := Retry{UID: string(rl.Claim.UID)}
	paths := []string{path.Join(files.CDIDir, files.CDIFileName(retry.UID)), path.Join(files.ClaimsDir, retry.UID, files.EndpointName)}
	retry.Granted[0], retry.Generation[0], retry.FilesBefore = k.held(worker, paths, "before")
	var stopped uint64
	if variant == "sandbox-recreate" {
		retry.Sandboxes, stopped = k.recreate(worker, rl.Pod)
	} else {
		retry.Replies = k.replay(worker, rl.Claim)
	}
	retry.Granted[1], retry.Generation[1], retry.FilesAfter = k.held(worker, paths, "after")
	b, err := k.c.exec(worker, "cat", "/var/lib/kubelet/dra_manager_state")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("kubelet-dra-checkpoint", "component-log", "kubelet-dra-checkpoint.json", b)
	retry.Checkpoint = checkpointCDI(b, retry.UID)
	k.snapshot("2-prepared-again")
	records := k.logs()
	if variant == "sandbox-recreate" {
		retry.Again = PreparedAgain(records[worker], retry.UID, stopped)
	}
	return SameUID(retry)
}

// installPrepare builds hack/demo/prepare static and copies it into
// node as dravoip-prepare.
func (k *caseRun) installPrepare(node string) {
	tool := filepath.Join(k.dir, "prepare")
	if _, err := command(k.c.root, "env", "CGO_ENABLED=0", "go", "build", "-o", tool, "./hack/demo/prepare"); err != nil {
		k.t.Fatal(err)
	}
	if _, err := command(k.c.root, k.c.runtime, "cp", tool, node+":/usr/local/bin/dravoip-prepare"); err != nil {
		k.t.Fatal(err)
	}
}

// replay sends the NodePrepareResources of claim twice to dra-voip-node's
// plugin socket on node with dravoip-prepare, and returns the replies.
func (k *caseRun) replay(node string, claim resourceapi.ResourceClaim) [][]byte {
	k.installPrepare(node)
	var replies [][]byte
	for i := range 2 {
		b, err := k.c.exec(node, "timeout", "60", "dravoip-prepare",
			"-namespace", "voip-ns1", "-name", claim.Name, "-uid", string(claim.UID))
		if err != nil {
			k.t.Log(err)
		}
		k.save(runjson.ID(fmt.Sprintf("prepare-%d", i+1)), "component-log", fmt.Sprintf("prepare-%d.json", i+1), b)
		replies = append(replies, b)
	}
	return replies
}

// sleeper turns admission off and runs, in voip-ns1 on node, a Pod that
// only sleeps, with a claim from a template of its own. A bound Pod
// names node itself, so the scheduler neither places it nor allocates
// its claim.
func (k *caseRun) sleeper(node, image string, bound bool) {
	k.admissionOff()
	t := resourceapi.ResourceClaimTemplate{TypeMeta: metav1.TypeMeta{APIVersion: "resource.k8s.io/v1", Kind: "ResourceClaimTemplate"},
		ObjectMeta: metav1.ObjectMeta{Name: "sleeper", Namespace: "voip-ns1"},
		Spec:       resourceapi.ResourceClaimTemplateSpec{Spec: resourceapi.ResourceClaimSpec{Devices: endpointRequest}}}
	p := corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Name: "sleeper", Namespace: "voip-ns1"},
		Spec: corev1.PodSpec{NodeSelector: map[string]string{corev1.LabelHostname: node}, Containers: []corev1.Container{{Name: "sleep", Image: image,
			Command: []string{"sleep", "infinity"}, Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "endpoint"}}}}},
			ResourceClaims: []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimTemplateName: new("sleeper")}}}}
	if bound {
		p.Spec.NodeSelector, p.Spec.NodeName = nil, node
	}
	k.apply("sleeper", t, p)
}

// recreate restarts kubelet on node, waits until dra-voip-node is
// registered again and stops p's sandbox, so that kubelet makes it anew
// and prepares its claim again. It waits at most 300 s for the new one
// and returns the sandboxes before and after, and the last event of
// dra-voip-node on node before the stop.
func (k *caseRun) recreate(node string, p corev1.Pod) (sandboxes [2]string, stopped uint64) {
	crictl := func(args ...string) string {
		b, err := k.c.exec(node, append([]string{"crictl", "--timeout", "30s"}, args...)...)
		if err != nil {
			k.t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	sandbox := func() string {
		return crictl("pods", "--name", p.Name, "--namespace", p.Namespace, "--state", "ready", "-q")
	}
	old := sandbox()
	since := fmt.Sprintf("@%d", time.Now().Unix())
	if _, err := k.c.exec(node, "systemctl", "restart", "kubelet"); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := waitFor(120*time.Second, func() bool {
		b, _ := k.c.exec(node, "journalctl", "-u", "kubelet", "--no-pager", "--since", since)
		for l := range strings.Lines(string(b)) {
			if strings.Contains(l, `"Registered DRA plugin"`) && strings.Contains(l, "dra.voip") {
				return true
			}
		}
		return false
	}); !ok {
		k.t.Fatalf("dra-voip-node was not registered with kubelet on %s 120 s after its restart", node)
	}
	stopped = k.lastEvent(node, "before-stop").Seq
	crictl("stopp", old)
	var now string
	waitFor(300*time.Second, func() bool {
		var q corev1.Pod
		now = sandbox()
		return now != "" && now != old && k.get(&q, "-n", p.Namespace, "pod", p.Name) == nil && ready(q)
	})
	k.save("sandboxes", "container-state", "sandboxes.txt", []byte(fmt.Sprintf("before %s\nafter %s\n", old, now)))
	return [2]string{old, now}, stopped
}

// lastEvent saves the log of dra-voip-node on node as of step and
// returns its last event.
func (k *caseRun) lastEvent(node, step string) events.Event {
	var pods corev1.PodList
	if err := k.get(&pods, "-n", "dra-voip-system", "pods", "-l", "app.kubernetes.io/name=dra-voip-node", "--field-selector", "spec.nodeName="+node); err != nil || len(pods.Items) != 1 {
		k.t.Fatalf("dra-voip-node on %s: %d Pods, %v", node, len(pods.Items), err)
	}
	b, err := k.c.kubectl("logs", "-n", "dra-voip-system", pods.Items[0].Name)
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("dra-voip-node-"+step), "component-log", "logs/dra-voip-node-"+step+".log", b)
	record, err := ReadEvents(bytes.NewReader(b))
	if err != nil || len(record) == 0 {
		k.t.Fatalf("the event record of dra-voip-node on %s: %d events, %v", node, len(record), err)
	}
	return record[len(record)-1]
}

// stateDB opens the copy of node's state.db that stateFile saves at
// step, read-only.
func (k *caseRun) stateDB(node, step string) *bolt.DB {
	db, err := bolt.Open(k.stateFile(node, step), 0o600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		k.t.Fatal(err)
	}
	return db
}

// stateFile saves a copy of state.db on node as state-STEP.db and
// returns its path. It reads the file until two reads agree, so that no
// write of dra-voip-node falls into the copy.
func (k *caseRun) stateFile(node, step string) string {
	var last []byte
	for range 5 {
		db, err := k.c.exec(node, "cat", "/var/lib/dra-voip/state.db")
		if err != nil {
			k.t.Fatal(err)
		}
		if bytes.Equal(db, last) {
			k.save(runjson.ID("state-db-"+step), "state-db", "state-"+step+".db", db)
			return filepath.Join(k.dir, "state-"+step+".db")
		}
		last = db
	}
	k.t.Fatalf("state.db on %s changed between each of five reads", node)
	return ""
}

// held returns, on node, the keys of claims.granted in state.db, the
// status.generation of node's record, 0 without one, and the SHA-256 of
// each of paths.
func (k *caseRun) held(node string, paths []string, step string) (granted, generation int64, sums map[string]string) {
	bdb := k.stateDB(node, step)
	err := bdb.View(func(tx *bolt.Tx) error {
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
	out, err := k.c.exec(node, append([]string{"sha256sum"}, paths...)...)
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
