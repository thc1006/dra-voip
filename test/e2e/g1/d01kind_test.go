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
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d01Variants are D01's variants; reply-timeout runs on a fault build.
var d01Variants = []string{"reply-timeout", "grpc-replay", "sandbox-recreate"}

// d01 runs a variant of D01. In grpc-replay relay-1 runs on the first
// worker, and its claim is prepared twice more through dra-voip-node's
// plugin socket on that node. In reply-timeout dra-voip-node delays its
// first reply by 50 s, past kubelet's 45 s, so kubelet prepares the claim
// again. In sandbox-recreate a Pod that only sleeps runs there instead,
// and kubelet prepares its claim again when it makes the Pod's sandbox
// anew.
func (k *caseRun) d01(variant string) []Observation {
	worker := k.c.Workers[0]
	k.inventory()
	name := "relay-1"
	if variant == "sandbox-recreate" {
		name = "sleeper"
		k.sleeper(worker, k.c.Images[3], false)
	} else {
		if variant == "reply-timeout" {
			k.faultImage()
			k.faults(worker, `[{"point":"prepare/before-reply","action":"delay","delay":"50s","count":1}]`)
		}
		k.add("voip-ns1", name, worker)
	}
	var rl Relay
	retry := Retry{Delayed: variant == "reply-timeout"}
	before := func() {
		retry.UID = string(rl.Claim.UID)
		var record string
		retry.Granted[0], record, retry.Epochs[0], retry.Generation[0], retry.FilesBefore = k.held(worker, retry.UID, "before")
		retry.Committed = record != ""
	}
	if retry.Delayed {
		// The delay fires after the grant's commit; grep fails until it is
		// logged.
		kind.WaitFor(120*time.Second, func() bool {
			var ok bool
			rl, ok = k.relay("voip-ns1", name)
			_, err := k.c.Exec(worker, "grep", "-qx", fault.PrepareBeforeReply+" delay", "/var/lib/dra-voip/fault-hits.log")
			return ok && err == nil
		})
		before()
	}
	if _, ok := kind.WaitFor(300*time.Second, func() bool { rl, _ = k.relay("voip-ns1", name); return ready(rl.Pod) }); !ok {
		k.snapshot("1-not-ready")
		k.logs()
		k.t.Fatalf("%s was not Ready in 300 s", name)
	}
	k.snapshot("1-running")
	var stopped events.Event
	switch variant {
	case "sandbox-recreate":
		before()
		retry.Sandboxes, stopped = k.recreate(worker, rl.Pod)
	case "grpc-replay":
		before()
		retry.Replies = k.replay(worker, rl.Claim)
	}
	retry.Granted[1], _, retry.Epochs[1], retry.Generation[1], retry.FilesAfter = k.held(worker, retry.UID, "after")
	b, err := k.c.Exec(worker, "cat", "/var/lib/kubelet/dra_manager_state")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("kubelet-dra-checkpoint", "component-log", "kubelet-dra-checkpoint.json", b)
	retry.Checkpoint, _ = checkpointCDI(b, retry.UID)
	k.snapshot("2-prepared-again")
	record := k.logs()[worker]
	retry.Gap = gap(record) > 0
	switch variant {
	case "sandbox-recreate":
		after, whole := Since(record, stopped)
		retry.Gap, retry.Again = !whole, PreparedAgain(after, retry.UID)
	case "reply-timeout":
		retry.Again = PreparedAgain(record, retry.UID)
		retry.Hits = k.faultHits(worker, fault.PrepareBeforeReply, "delay")
		var failed corev1.EventList
		if err := k.get(&failed, "-n", "voip-ns1", "events", "--field-selector", "involvedObject.name="+name+",reason=FailedPrepareDynamicResources"); err != nil {
			k.t.Fatal(err)
		}
		retry.Failed = len(failed.Items)
		retry.Journal = k.kubeletJournal(worker, time.Now())
	}
	return SameUID(retry)
}

// faults renames entries into place as faults.json on node, where a
// dra-voip-node built with the dravoip_faults tag may read it at any
// time, and saves them.
func (k *caseRun) faults(node, entries string) {
	if _, err := k.c.Exec(node, "sh", "-c", `cd /var/lib/dra-voip && printf '%s' "$1" >faults.json.tmp && mv faults.json.tmp faults.json`, "sh", entries); err != nil {
		k.t.Fatal(err)
	}
	k.save("faults", "harness-log", "faults.json", []byte(entries))
}

// TestFaultsRename wants faults to leave alone the file that a reader
// opened before. It needs no cluster.
func TestFaultsRename(t *testing.T) {
	dir := t.TempDir()
	node := filepath.Join(dir, "node")
	// The runtime runs exec's command here, with node as /var/lib/dra-voip.
	runtime := "#!/bin/sh\nshift 4\nscript=$(echo \"$1\" | sed 's,/var/lib/dra-voip,node,')\nshift\nexec sh -c \"$script\" \"$@\"\n"
	if err := errors.Join(os.Mkdir(node, 0o755), os.WriteFile(filepath.Join(dir, "runtime"), []byte(runtime), 0o755),
		os.WriteFile(filepath.Join(node, "faults.json"), []byte("old"), 0o644)); err != nil {
		t.Fatal(err)
	}
	open, err := os.Open(filepath.Join(node, "faults.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Close() }()
	k := &caseRun{t: t, c: &kind.Cluster{Root: dir, Runtime: filepath.Join(dir, "runtime")}, r: &VariantRun{}, dir: dir}
	k.faults("worker", revokeFault)
	if b, err := os.ReadFile(filepath.Join(node, "faults.json")); err != nil || string(b) != revokeFault {
		t.Errorf("faults.json: %q, %v, want %q", b, err, revokeFault)
	}
	if b, err := io.ReadAll(open); err != nil || string(b) != "old" {
		t.Errorf("the file open before: %q, %v, want it unchanged", b, err)
	}
}

// installPrepare builds hack/demo/prepare static and copies it into
// node as dravoip-prepare.
func (k *caseRun) installPrepare(node string) {
	tool := filepath.Join(k.dir, "prepare")
	if _, err := kind.Command(k.c.Root, "env", "CGO_ENABLED=0", "go", "build", "-o", tool, "./hack/demo/prepare"); err != nil {
		k.t.Fatal(err)
	}
	if _, err := kind.Command(k.c.Root, k.c.Runtime, "cp", tool, node+":/usr/local/bin/dravoip-prepare"); err != nil {
		k.t.Fatal(err)
	}
}

// replay sends the NodePrepareResources of claim twice to dra-voip-node's
// plugin socket on node with dravoip-prepare, and returns the replies.
func (k *caseRun) replay(node string, claim resourceapi.ResourceClaim) [][]byte {
	k.installPrepare(node)
	var replies [][]byte
	for i := range 2 {
		b, err := k.c.Exec(node, "timeout", "60", "dravoip-prepare",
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
func (k *caseRun) recreate(node string, p corev1.Pod) (sandboxes [2]string, stopped events.Event) {
	crictl := func(args ...string) string {
		b, err := k.c.Exec(node, append([]string{"crictl", "--timeout", "30s"}, args...)...)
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
	if _, err := k.c.Exec(node, "systemctl", "restart", "kubelet"); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := kind.WaitFor(120*time.Second, func() bool {
		b, _ := k.c.Exec(node, "journalctl", "-u", "kubelet", "--no-pager", "--since", since)
		for l := range strings.Lines(string(b)) {
			if strings.Contains(l, `"Registered DRA plugin"`) && strings.Contains(l, "dra.voip") {
				return true
			}
		}
		return false
	}); !ok {
		k.t.Fatalf("dra-voip-node was not registered with kubelet on %s 120 s after its restart", node)
	}
	stopped = k.lastEvent(node, "before-stop")
	crictl("stopp", old)
	var now string
	kind.WaitFor(300*time.Second, func() bool {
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
	var b []byte
	var err error
	// A restarted kubelet can register plugins before it knows its Pods.
	if _, ok := kind.WaitFor(60*time.Second, func() bool {
		b, err = k.c.Kubectl("logs", "-n", "dra-voip-system", pods.Items[0].Name)
		return !kubeletMissesPod(err)
	}); !ok {
		k.t.Fatalf("kubelet on %s did not know dra-voip-node's Pod after 60 s: %v", node, err)
	}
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

// stateFile saves a copy of state.db on node, which stateCopy takes, as
// state-STEP.db and returns its path.
func (k *caseRun) stateFile(node, step string) string {
	db, err := k.c.Exec(node, "sh", "-c", stateCopy, "sh", "/var/lib/dra-voip/state.db")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("state-db-"+step), "state-db", "state-"+step+".db", db)
	return filepath.Join(k.dir, "state-"+step+".db")
}

// granted returns the keys of claims.granted in node's state.db and the
// record of uid's grant there, "" without one. The bucket is made with
// the first grant.
func (k *caseRun) granted(node, uid, step string) (n int64, record string) {
	bdb := k.stateDB(node, step)
	err := bdb.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket([]byte("claims.granted")); b != nil {
			n = int64(b.Stats().KeyN)
		}
		return nil
	})
	err = errors.Join(err, state.View(bdb, func(tx *state.LocalTx) error {
		e, _, err := tx.Claim(state.Granted, uid)
		record = e.Record
		return err
	}), bdb.Close())
	if err != nil {
		k.t.Fatal(err)
	}
	return n, record
}

// held returns, on node, the keys of claims.granted in state.db, the
// record of uid's grant, "" without one, uid's RelayEpochs, the
// record's status.generation, 0 without it, and the SHA-256 of uid's CDI
// spec and endpoint.json.
func (k *caseRun) held(node, uid, step string) (granted int64, record string, epochs, generation int64, sums map[string]string) {
	granted, record = k.granted(node, uid, step)
	// Before the record: a RelayEpoch is made after its CAS.
	var res v1alpha1.RelayEpochList
	if err := k.get(&res, "relayepochs"); err != nil {
		k.t.Fatal(err)
	}
	for _, re := range res.Items {
		if re.Spec.ClaimUID == uid {
			epochs++
		}
	}
	if record != "" {
		var eo v1alpha1.EndpointOwnership
		if err := k.get(&eo, "endpointownership", record); err != nil {
			k.t.Fatal(err)
		}
		generation = eo.Status.Generation
	}
	out, err := k.c.Exec(node, "sha256sum", path.Join(files.CDIDir, files.CDIFileName(uid)), path.Join(files.ClaimsDir, uid, files.EndpointName))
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
	return granted, record, epochs, generation, sums
}

// checkpointCDI returns the CDI ID that kubelet's DRA checkpoint holds
// for claim uid of dra.voip, or "", and whether b is a whole checkpoint.
func checkpointCDI(b []byte, uid string) (string, bool) {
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
		return "", false
	}
	for _, c := range data.ClaimInfoStateList {
		if d := c.DriverState["dra.voip"].Devices; c.ClaimUID == uid && len(d) == 1 && len(d[0].CDIDeviceIDs) == 1 {
			return d[0].CDIDeviceIDs[0], true
		}
	}
	return "", true
}
