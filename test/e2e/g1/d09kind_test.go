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
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d09Variants are D09-MVP's variants.
var d09Variants = []string{"upgrade", "same-hostpath", "other-hostpath", "other-sa"}

// publishers selects the Pods of dra-voip-node and of the second DaemonSet.
const publishers = "app.kubernetes.io/name in (dra-voip-node,dra-voip-node-second)"

// stuckAfter is how long a container of the second dra-voip-node runs until it
// counts as one that does not end. In earlier runs, kubelet's start and end
// times of one were at most a second apart.
const stuckAfter = 30 * time.Second

// d09 runs a variant of D09-MVP on the first worker, under a watch of its
// slices: an upgrade of dra-voip-node's image while relay-1 runs there,
// also under a watch of its dra-voip-node Pods, a second DaemonSet on the
// same or another hostPath, or writes of a dra.voip slice by another
// service account.
func (k *caseRun) d09(variant string) []Observation {
	worker := k.c.Workers[0]
	k.inventory()
	p := Publishers{Same: variant != "upgrade"}
	if variant == "upgrade" {
		p.Block = k.relayOn(worker).Claim.Status.Allocation.Devices.Results[0].Device
		// Decision 11 gives a new taint 10 s to reach the slice; waiting for it
		// keeps the watch from starting on a version from before relay-1.
		if _, ok := kind.WaitFor(15*time.Second, func() bool { return k.taint(worker, p.Block) != "" }); !ok {
			p.Setup = p.Block + " had no taint in the worker's slices 15 s after relay-1 was Ready"
		}
	}
	relay, conflicts := k.relayUID(), len(k.record(worker).Status.Conflicts)
	p.Before = k.nodeSlices(worker)
	file := filepath.Join(k.dir, "watches", "slices.json")
	sw, err := k.c.Watch(file, "resourceslices", "--field-selector", "spec.nodeName="+worker)
	if err != nil {
		k.t.Fatal(err)
	}
	k.snapshot("1-before")
	var refused Observation
	switch variant {
	case "upgrade":
		pods := filepath.Join(k.dir, "watches", "pods.json")
		pw, err := k.c.Watch(pods, "-n", "dra-voip-system", "pods", "-l", "app.kubernetes.io/name=dra-voip-node", "--field-selector", "spec.nodeName="+worker)
		if err != nil {
			k.t.Fatal(err)
		}
		p.Upgrade = &Upgrade{}
		if old := k.nodePods(worker); len(old) == 1 {
			p.Upgrade.Old = string(old[0].UID)
		}
		var setup string
		p.Polls, setup = k.upgrade(worker)
		p.Setup = cmp.Or(p.Setup, setup)
		p.Upgrade.Whole = pw.Stop()
		if p.Upgrade.Pods, err = kind.Objects[corev1.Pod](pods); err != nil {
			k.t.Fatal(err)
		}
		p.Upgrade.Registers, p.Upgrade.Records = k.podEvents(p.Upgrade.Pods, p.Upgrade.Old)
	case "other-sa":
		before, _ := k.publishers(worker)
		refused = WritesRefused(k.otherWrites(worker))
		after, _ := k.publishers(worker)
		p.Polls = [][]string{before, after}
	default:
		var s Second
		p.Polls, s = k.second(worker, variant == "other-hostpath")
		refused = SecondRefused(s)
	}
	p.Whole = sw.Stop()
	if p.Slices, err = kind.Objects[resourceapi.ResourceSlice](file); err != nil {
		k.t.Fatal(err)
	}
	p.After = k.nodeSlices(worker)
	p.Kept = relay != "" && k.relayUID() == relay && len(k.record(worker).Status.Conflicts) == conflicts
	k.snapshot("2-after")
	if variant == "upgrade" {
		// The other worker's Pod may be replaced only now, and its log goes
		// with it. The case judges the first worker, so a rollout that does
		// not end is only logged.
		if err := k.rolledOut(); err != nil {
			k.t.Log(err)
		}
	}
	k.saveLogs("")
	if variant == "upgrade" {
		return []Observation{OnePublisher(p)}
	}
	return []Observation{OnePublisher(p), refused}
}

// relayUID returns the UID of relay-1 in voip-ns1 while it is Ready, or "".
func (k *caseRun) relayUID() string {
	if r, _ := k.relay("voip-ns1", "relay-1"); ready(r.Pod) {
		return string(r.Pod.UID)
	}
	return ""
}

// nodeSlices returns node's dra.voip slices.
func (k *caseRun) nodeSlices(node string) []resourceapi.ResourceSlice {
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices", "--field-selector", "spec.nodeName="+node); err != nil {
		k.t.Fatal(err)
	}
	return list.Items
}

// podEvents returns, by the UID of each Pod in pods but old that is
// still there and had at most one container before its current one, the
// times of the register events in the logs of its containers and those
// logs' events, oldest first.
func (k *caseRun) podEvents(pods []corev1.Pod, old string) (registers map[string][]time.Time, records map[string][]events.Event) {
	registers, records = map[string][]time.Time{}, map[string][]events.Event{}
	tried := map[string]bool{old: true}
	for _, p := range pods {
		if tried[string(p.UID)] {
			continue
		}
		tried[string(p.UID)] = true
		var now corev1.Pod
		if k.get(&now, "-n", "dra-voip-system", "pod", p.Name) != nil || now.UID != p.UID ||
			len(now.Status.ContainerStatuses) != 1 || now.Status.ContainerStatuses[0].RestartCount > 1 {
			continue
		}
		var times []time.Time
		var all []events.Event
		read := true
		n := now.Status.ContainerStatuses[0].RestartCount
		for i := range n + 1 {
			previous := i < n
			b, err := k.c.Kubectl("logs", "-n", "dra-voip-system", p.Name, fmt.Sprintf("--previous=%t", previous))
			if previous {
				k.save(runjson.ID("previous-"+p.Name), "component-log", "logs/previous-"+p.Name+".log", b)
			}
			record, rerr := ReadEvents(bytes.NewReader(b))
			read = read && err == nil && rerr == nil
			for _, e := range record {
				if e.Kind == "register" {
					times = append(times, time.Unix(0, e.Realtime))
				}
			}
			all = append(all, record...)
		}
		if read {
			registers[string(p.UID)], records[string(p.UID)] = times, all
		}
	}
	return registers, records
}

// publishers returns the UIDs of the Pods of the chart's dra-voip-node
// DaemonSet on node, but those being deleted, which the DaemonSet
// replaces at once, and the Pods of the second one there.
func (k *caseRun) publishers(node string) (uids []string, second []corev1.Pod) {
	var pods corev1.PodList
	if err := k.get(&pods, "-n", "dra-voip-system", "pods", "-l", publishers, "--field-selector", "spec.nodeName="+node); err != nil {
		k.t.Fatal(err)
	}
	for _, p := range pods.Items {
		switch {
		case p.Labels["app.kubernetes.io/name"] == "dra-voip-node-second":
			second = append(second, p)
		case p.DeletionTimestamp == nil:
			uids = append(uids, string(p.UID))
		}
	}
	return uids, second
}

// upgrade upgrades the chart with dra-voip-node's image under a label of
// its own, so that it has another digest, and lists the Pods of
// dra-voip-node on node every second for up to 180 s, until a new one is
// the only one there and Ready. It returns the polls and why the upgrade
// did not replace the Pod, if it did not.
func (k *caseRun) upgrade(node string) ([][]string, string) {
	digest := k.nodeImage("e2e-upgrade")
	old := k.nodePods(node)
	k.setNodeImage(digest)
	var polls [][]string
	for start := time.Now(); time.Since(start) < 180*time.Second; time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		uids, _ := k.publishers(node)
		polls = append(polls, uids)
		if len(uids) == 1 && (len(old) != 1 || uids[0] != string(old[0].UID)) && k.nodeReady(node) {
			return polls, ""
		}
	}
	return polls, "no new dra-voip-node Pod was Ready on " + node + " within 180 s of the upgrade"
}

// second runs, on node, a copy of dra-voip-node's DaemonSet with the
// same service account and a /readyz port of its own, on another
// hostPath for its state if otherPath, and lists the Pods of both on
// node for up to 120 s, until two of the copy's containers ended:
// kubelet starts the second at once and the third 10 s later. It reads
// each one's log as soon as it ended, by its ID, since kubelet keeps
// only the last one that ended.
func (k *caseRun) second(node string, otherPath bool) ([][]string, Second) {
	var ds appsv1.DaemonSet
	if err := k.get(&ds, "-n", "dra-voip-system", "daemonset", "dra-voip-node"); err != nil {
		k.t.Fatal(err)
	}
	k.apply("second-daemonset", secondDaemonSet(ds, node, k.secondImage(), otherPath))
	var polls [][]string
	s := Second{Logs: map[string]string{}}
	for start := time.Now(); time.Since(start) < 120*time.Second && s.Exits < 2; time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // poll interval
		uids, second := k.publishers(node)
		polls = append(polls, uids)
		for _, p := range second {
			s.Scheduled = true
			for _, c := range p.Status.ContainerStatuses {
				s.Exits = int(c.RestartCount)
				s.Running, s.RanOn = "", false
				if r := c.State.Running; r != nil {
					s.Running, s.RanOn = c.ContainerID, time.Since(r.StartedAt.Time) >= stuckAfter
				}
				if c.State.Terminated != nil {
					s.Exits++
				}
				for _, t := range []*corev1.ContainerStateTerminated{c.LastTerminationState.Terminated, c.State.Terminated} {
					if t == nil {
						continue
					}
					if !slices.Contains(s.Ended, t.ContainerID) {
						s.Ended = append(s.Ended, t.ContainerID)
					}
					if _, ok := s.Logs[t.ContainerID]; !ok {
						k.secondLog(node, t.ContainerID, s.Logs)
					}
				}
			}
		}
	}
	if s.Running != "" {
		k.secondLog(node, s.Running, s.Logs)
	}
	return polls, s
}

// secondLog saves the log of container id on node, both its streams, and
// adds it to logs. A log that cannot be read is left out.
func (k *caseRun) secondLog(node, id string, logs map[string]string) {
	hex := strings.TrimPrefix(id, "containerd://")
	b, err := k.c.Exec(node, "sh", "-c", `crictl logs "$1" 2>&1`, "sh", hex)
	if err != nil {
		k.t.Log(err)
		return
	}
	logs[id] = string(b)
	name := "second-" + hex[:min(12, len(hex))]
	k.save(runjson.ID(name), "component-log", "logs/dra-voip-node-"+name+".log", b)
}

// nodeImage builds dra-voip-node's image again as
// localhost/dra-voip/dra-voip-node:TAG, with the binary built with the
// go build flags in build (if any) in place of its own, loads it into the
// cluster's registry, lists it as a test image and returns its digest there.
func (k *caseRun) nodeImage(tag string, build ...string) string {
	var rec kind.ImageRecord
	b, err := os.ReadFile(filepath.Join(k.c.Root, "_output", "images", "dra-voip-node.json"))
	if err != nil || json.Unmarshal(b, &rec) != nil {
		k.t.Fatalf("the record of dra-voip-node's image: %v", err)
	}
	ctx := filepath.Join(k.dir, "image-"+tag)
	if err := os.MkdirAll(ctx, 0o755); err != nil {
		k.t.Fatal(err)
	}
	file := fmt.Sprintf("FROM %s\nLABEL dra-voip.e2e=%s\n", rec.Image, tag)
	if len(build) > 0 {
		args := append(append([]string{"CGO_ENABLED=0", "go", "build"}, build...), "-trimpath", "-o", filepath.Join(ctx, "dra-voip-node"), "./cmd/dra-voip-node")
		if _, err := kind.Command(k.c.Root, "env", args...); err != nil {
			k.t.Fatal(err)
		}
		file += "COPY dra-voip-node /usr/local/bin/dra-voip-node\n"
	}
	if err := os.WriteFile(filepath.Join(ctx, "Containerfile"), []byte(file), 0o644); err != nil {
		k.t.Fatal(err)
	}
	d, err := kind.BuildImage(k.t.Context(), k.c.Root, k.c.Runtime, k.c.Name, ctx, "localhost/dra-voip/dra-voip-node:"+tag, rec)
	if err != nil {
		k.t.Fatal(err)
	}
	k.c.Tests = append(k.c.Tests, d)
	return d
}

// secondImage builds dra-voip-node's image with secondReadyzPort as its
// /readyz port, through a build overlay of pkg/endpoint's collision.go.
func (k *caseRun) secondImage() string {
	file, err := filepath.Abs(filepath.Join(k.c.Root, "pkg", "endpoint", "collision.go"))
	if err != nil {
		k.t.Fatal(err)
	}
	src, err := os.ReadFile(file)
	if err != nil {
		k.t.Fatal(err)
	}
	b, err := readyzSource(src, secondReadyzPort)
	if err != nil {
		k.t.Fatal(err)
	}
	dir, err := filepath.Abs(filepath.Join(k.dir, "overlay"))
	if err != nil {
		k.t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		k.t.Fatal(err)
	}
	overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {file: filepath.Join(dir, "collision.go")}})
	for name, data := range map[string][]byte{"collision.go": b, "overlay.json": overlay} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			k.t.Fatal(err)
		}
	}
	return k.nodeImage("e2e-readyz", "-overlay", filepath.Join(dir, "overlay.json"))
}

// setNodeImage upgrades the chart to dra-voip-node's image digest.
func (k *caseRun) setNodeImage(digest string) {
	out, err := k.c.Helm("upgrade", "dra-voip", "deployments/helm/dra-voip", "--reuse-values", "--set", "images.node="+digest)
	k.save(runjson.ID("helm-upgrade-"+digest[len(digest)-12:]), "harness-log", "helm-upgrade-"+digest[len(digest)-12:]+".txt", out)
	if err != nil {
		k.t.Fatal(err)
	}
}

// otherWrites creates and updates a dra.voip slice of node as another
// service account, which RBAC allows to write slices, then creates
// another driver's slice of node as dra-voip-node on node, and returns
// the writes.
func (k *caseRun) otherWrites(node string) []Write {
	const sa = "e2e-other"
	k.apply("other-sa",
		corev1.ServiceAccount{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"}, ObjectMeta: metav1.ObjectMeta{Name: sa, Namespace: "default"}},
		rbacv1.ClusterRole{TypeMeta: metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"}, ObjectMeta: metav1.ObjectMeta{Name: sa},
			Rules: []rbacv1.PolicyRule{{APIGroups: []string{"resource.k8s.io"}, Resources: []string{"resourceslices"}, Verbs: []string{"get", "list", "create", "update", "patch"}}}},
		rbacv1.ClusterRoleBinding{TypeMeta: metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"}, ObjectMeta: metav1.ObjectMeta{Name: sa},
			RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: sa},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: sa, Namespace: "default"}}})
	user := "system:serviceaccount:default:" + sa
	// A 403 before the binding applies would void the attempt.
	k.untilAllowed(user, "create", "resourceslices.resource.k8s.io")
	as := "--as=" + user
	slice := resourceapi.ResourceSlice{TypeMeta: metav1.TypeMeta{APIVersion: "resource.k8s.io/v1", Kind: "ResourceSlice"}, ObjectMeta: metav1.ObjectMeta{Name: "e2e-other"},
		Spec: resourceapi.ResourceSliceSpec{Driver: "dra.voip", NodeName: &node, Pool: resourceapi.ResourcePool{Name: node, ResourceSliceCount: 1}}}
	b, err := json.Marshal(slice)
	if err != nil {
		k.t.Fatal(err)
	}
	f := filepath.Join(k.dir, "other-slice.json")
	if err := os.WriteFile(f, b, 0o644); err != nil {
		k.t.Fatal(err)
	}
	slice.Name, slice.Spec.Driver, slice.Spec.Pool.Name = "e2e-gpu", "gpu.example.com", node+"-gpu"
	if b, err = json.Marshal(slice); err != nil {
		k.t.Fatal(err)
	}
	gpu := filepath.Join(k.dir, "gpu-slice.json")
	if err := os.WriteFile(gpu, b, 0o644); err != nil {
		k.t.Fatal(err)
	}
	var writes []Write
	for _, w := range []struct {
		name, msg string
		args      []string
	}{
		{"other-create", "of its own node only", []string{"create", "-f", f, as}},
		{"other-label", "of its own node only", []string{"label", "resourceslice", k.nodeSlices(node)[0].Name, "e2e=other", as}},
		{"node-create-gpu", "writes no ResourceSlice of another driver", []string{"create", "-f", gpu,
			"--as=system:serviceaccount:dra-voip-system:dra-voip-node", "--as-user-extra=authentication.kubernetes.io/node-name=" + node}},
	} {
		out, err := k.c.Kubectl(w.args...)
		e := ""
		if err != nil {
			e = err.Error()
		}
		k.save(runjson.ID(w.name), "harness-log", w.name+".txt", append(out, e...))
		writes = append(writes, Write{e, w.msg})
	}
	return writes
}
