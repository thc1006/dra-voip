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
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// caseRun is one variant of a case as it runs.
type caseRun struct {
	t   *testing.T
	c   *kind.Cluster
	r   *VariantRun
	dir string
	// bound are relay-1 and relay-2 once Ready, and slices the slices then.
	bound  []Bound
	slices []resourceapi.ResourceSlice
	// records are the event records of dra-voip-node by node, at the end.
	records map[string][]events.Event
	// lostLogs say why the records that logs returned lack events of
	// dra-voip-node, if they do, and unread why the last read of a Pod does.
	// reads are the last reads by Pod, and judged those of the last logs.
	lostLogs []string
	unread   map[types.UID]string
	reads    map[types.UID]logRead
	judged   map[types.UID]logRead
	first    firstPods
}

// k01 runs a variant of K01.
func (k *caseRun) k01(variant string) []Observation {
	first, other := k.c.Workers[0], k.c.Workers[1]
	branch := k.del
	if strings.HasSuffix(variant, "-add") {
		branch = k.grow
	}
	switch {
	case variant == "control-trap":
		return k.trap(k.c.Images[2])
	case variant == "control-reclaim":
		return k.reclaim(first, k.c.Images[2])
	case strings.HasPrefix(variant, "rev-"):
		return k.steps(other, first, branch)
	}
	return k.steps(first, other, branch)
}

func (k *caseRun) save(id runjson.ID, kind runjson.FileKind, path string, b []byte) {
	if err := k.r.Save(k.dir, id, kind, path, b); err != nil {
		k.t.Fatal(err)
	}
}

// judged saves in, what a judge gets to see of the run, as
// judged/NAME.json and returns it as read back from there.
func judged[T any](k *caseRun, name string, in T) T {
	path := "judged/" + name + ".json"
	b, err := EncodeJudged(in)
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("judged-"+name), "timeline", path, b)
	out, err := ReadJudged[T](k.dir, path, k.r.Files)
	if err != nil {
		k.t.Fatal(err)
	}
	return out
}

// judgedRun is judged of what input reads from the run's files.
func judgedRun[T any](k *caseRun, name string, input func(*runFiles) T) T {
	f := &runFiles{dir: k.dir}
	in := input(f)
	if f.err != nil {
		k.t.Fatal(f.err)
	}
	return judged(k, name, in)
}

func (k *caseRun) snapshot(step string) {
	b, err := k.c.Snapshot()
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("snapshot-"+step), "api-snapshot", "snapshots/"+step+".json", b)
	if err := k.r.NotePods(b, k.c.Images, k.c.Tests, k.c.Records); err != nil {
		k.t.Fatal(err)
	}
	for _, w := range k.c.Workers {
		// A spec that an Unprepare removes meanwhile is skipped.
		specs, err := k.c.Exec(w, "sh", "-c", `for f in /var/run/cdi/dra.voip-claim-*.json; do cat "$f" 2>/dev/null; done; true`)
		if err != nil {
			k.t.Fatal(err)
		}
		if err := k.r.NoteSpecs(specs); err != nil {
			k.t.Fatal(err)
		}
	}
}

// get decodes the object kubectl gets with args into v.
func (k *caseRun) get(v any, args ...string) error { return k.c.Get(v, args...) }

// relay returns a relay Pod and its claim; ok is false while the Pod
// has no claim.
func (k *caseRun) relay(ns, name string) (r Relay, ok bool) {
	if k.get(&r.Pod, "-n", ns, "pod", name) != nil || len(r.Pod.Status.ResourceClaimStatuses) == 0 {
		return r, false
	}
	cs := r.Pod.Status.ResourceClaimStatuses[0]
	return r, cs.ResourceClaimName != nil && k.get(&r.Claim, "-n", ns, "resourceclaim", *cs.ResourceClaimName) == nil
}

// add asks for relay name in ns, on the comma-separated nodes if any,
// with a Relay, and returns the Relay as created.
func (k *caseRun) add(ns, name, nodes string) []byte {
	b, err := k.c.AddRelay(k.t, ns, name, nodes)
	if err != nil {
		k.t.Fatal(err)
	}
	return b
}

// relays returns the relays that the Relays of ns ask for, each with its
// comma-separated nodes.
func (k *caseRun) relays(ns string) map[string]string {
	var l v1alpha1.RelayList
	if err := k.get(&l, "-n", ns, "relays.dra.voip"); err != nil {
		k.t.Fatal(err)
	}
	m := map[string]string{}
	for _, r := range l.Items {
		m[r.Name] = strings.Join(r.Spec.NodeNames, ",")
	}
	return m
}

// published reports whether each worker publishes one device of
// dra.voip, without a taint.
func (k *caseRun) published() bool {
	var list resourceapi.ResourceSliceList
	return k.get(&list, "resourceslices") == nil && k.untainted(list.Items)
}

// untainted reports whether items give each worker one device of
// dra.voip, without a taint.
func (k *caseRun) untainted(items []resourceapi.ResourceSlice) bool {
	n := map[string]int{}
	for _, s := range items {
		for _, d := range s.Spec.Devices {
			if s.Spec.Driver == "dra.voip" && s.Spec.NodeName != nil && len(d.Taints) == 0 {
				n[*s.Spec.NodeName]++
			}
		}
	}
	return n[k.c.Workers[0]] == 1 && n[k.c.Workers[1]] == 1
}

// ready applies the EndpointOwnerships and returns how long after the
// apply began each worker published one device without a taint; ok is
// false after 120 s, and err is set when the watch cannot time the
// publish or the apply fails. A watch started before the apply sees the
// publish, so the run time of a poll's kubectl does not count.
func (k *caseRun) ready() (took time.Duration, ok bool, err error) {
	cmd := exec.Command("kubectl", "--kubeconfig", filepath.Join(k.c.Dir, "kubeconfig"), "get", "--raw",
		"/apis/resource.k8s.io/v1/resourceslices?watch=true&allowWatchBookmarks=true&sendInitialEvents=true&resourceVersionMatch=NotOlderThan")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, false, err
	}
	if err := cmd.Start(); err != nil {
		return 0, false, err
	}
	listed, at := make(chan struct{}), make(chan time.Time, 1)
	defer func() {
		_ = cmd.Process.Kill()
		for range at {
		}
		_ = cmd.Wait()
	}()
	// status is an ERROR event's message, set before at is closed.
	var status string
	go func() {
		defer close(at)
		items := map[string]resourceapi.ResourceSlice{}
		d := json.NewDecoder(out)
		for {
			var e struct {
				Type   string
				Object json.RawMessage
			}
			if d.Decode(&e) != nil {
				return
			}
			if e.Type == "ERROR" {
				var st metav1.Status
				_ = json.Unmarshal(e.Object, &st)
				status = st.Message
				return
			}
			var s resourceapi.ResourceSlice
			if json.Unmarshal(e.Object, &s) != nil {
				return
			}
			switch e.Type {
			case "BOOKMARK":
				// The server marks the end of the slices it had, once.
				if s.Annotations[metav1.InitialEventsAnnotationKey] == "true" {
					close(listed)
				}
			case "DELETED":
				delete(items, s.Name)
			default:
				items[s.Name] = s
			}
			if k.untainted(slices.Collect(maps.Values(items))) {
				at <- time.Now()
				return
			}
		}
	}()
	// ended stops kubectl, which may still run after a bad event.
	ended := func() error {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("the watch of ResourceSlices ended: %s", strings.TrimSpace(status+" "+stderr.String()))
	}
	select {
	case <-listed:
	case _, sent := <-at:
		if sent {
			return 0, false, errors.New("each worker published its device before the apply")
		}
		return 0, false, ended()
	case <-time.After(30 * time.Second):
		return 0, false, errors.New("the watch of ResourceSlices listed nothing in 30 s")
	}
	start := time.Now()
	if _, err := k.c.Kubectl("apply", "-f", k.c.Manifests); err != nil {
		return 0, false, err
	}
	select {
	case t, sent := <-at:
		if !sent {
			return 0, false, ended()
		}
		return t.Sub(start), true, nil
	case <-time.After(120 * time.Second):
		return 0, false, nil
	}
}

// inventory applies the EndpointOwnerships and waits up to 120 s until
// each worker publishes its device.
func (k *caseRun) inventory() {
	if _, err := k.c.Kubectl("apply", "-f", k.c.Manifests); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := kind.WaitFor(120*time.Second, k.published); !ok {
		k.t.Fatal("the workers did not publish their devices in 120 s")
	}
}

// TestReadyEndsAtPublish checks that K01's ready window ends when the
// watch sees the publish, not when a slow poll returns. It needs no
// cluster:
//
//	go test ./test/e2e/g1 -tags e2e -count=1 -run TestReadyEndsAtPublish
func TestReadyEndsAtPublish(t *testing.T) {
	// The watch takes 3 s to list worker2's tainted device, with a bookmark
	// that does not end the list. The apply takes 3 s; 2 s later both workers
	// publish a device without a taint, worker's in a slice that replaced
	// another. A bookmark comes between. A poll takes 8 s.
	kubectl := `#!/bin/sh
cd "$(dirname "$0")"
slice() { echo '{"type":"'$1'","object":{"metadata":{"name":"'$2'"},"spec":{"driver":"dra.voip","nodeName":"'${2%-b}'","devices":[{"name":"d"'$3'}]}}}'; }
case "$*" in
*" get --raw "*)
	slice ADDED worker2 ',"taints":[{"key":"k","effect":"NoSchedule"}]'
	echo '{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"8"}}}'
	sleep 3
	touch listed
	echo '{"type":"BOOKMARK","object":{"metadata":{"annotations":{"k8s.io/initial-events-end":"true"}}}}'
	until [ -e applied ]; do sleep 0.05; done
	echo '{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"9"}}}'
	sleep 1
	slice ADDED worker ''
	slice ADDED worker-b ''
	slice DELETED worker ''
	sleep 1
	slice MODIFIED worker2 ''
	exec sleep 60 ;;
*" apply "*) [ -e listed ] || touch early; sleep 3; touch applied ;;
*" get "*) sleep 8; echo '{"items":[{"spec":{"driver":"dra.voip","nodeName":"worker","devices":[{"name":"d"}]}},{"spec":{"driver":"dra.voip","nodeName":"worker2","devices":[{"name":"d"}]}}]}' ;;
esac
`
	k := fakeKubectl(t, kubectl)
	begin := time.Now()
	took, ok, err := k.ready()
	if err != nil || !ok || took < 4500*time.Millisecond || took > 7500*time.Millisecond {
		t.Errorf("ready: %v, %v, %v; want true and the publish about 5 s after the apply began", took, ok, err)
	}
	if d := time.Since(begin); d > 20*time.Second {
		t.Errorf("ready returned after %v; the watch must end with it", d)
	}
	if _, err := os.Stat(filepath.Join(k.c.Dir, "early")); err == nil {
		t.Error("the apply ran before the watch listed the slices")
	}
}

// TestReadyFails checks that ready returns an error, without waiting for
// kubectl, when the watch of ResourceSlices cannot time the publish.
func TestReadyFails(t *testing.T) {
	kubectl := `#!/bin/sh
cd "$(dirname "$0")"
case "$*" in
*" get --raw "*)
	case $FAKE_WATCH in
	refused) echo 'Error from server (BadRequest): sendInitialEvents is not supported' >&2; exit 1 ;;
	published)
		for n in worker worker2; do
			echo '{"type":"ADDED","object":{"metadata":{"name":"'$n'"},"spec":{"driver":"dra.voip","nodeName":"'$n'","devices":[{"name":"d"}]}}}'
		done
		exec sleep 60 ;;
	malformed) echo '{"type":"ADDED","object":{"spec":{"devices":1}}}'; exec sleep 60 ;;
	esac
	echo '{"type":"BOOKMARK","object":{"metadata":{"annotations":{"k8s.io/initial-events-end":"true"}}}}'
	until [ -e applied ]; do sleep 0.05; done
	[ "$FAKE_WATCH" = ended ] && exit 0
	echo 'stream closed' >&2
	echo '{"type":"ERROR","object":{"kind":"Status","message":"too old resource version: 1 (9)","code":410}}'
	exec sleep 60 ;;
*" apply "*) touch applied ;;
esac
`
	for _, c := range []struct{ watch, want string }{
		{"refused", "sendInitialEvents is not supported"},
		{"published", "before the apply"},
		{"malformed", "the watch of ResourceSlices ended"},
		{"ended", "the watch of ResourceSlices ended"},
		{"error", "too old resource version: 1 (9) stream closed"},
	} {
		t.Run(c.watch, func(t *testing.T) {
			k := fakeKubectl(t, kubectl)
			t.Setenv("FAKE_WATCH", c.watch)
			begin := time.Now()
			_, _, err := k.ready()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("ready: %v; want an error with %q", err, c.want)
			}
			if d := time.Since(begin); d > 20*time.Second {
				t.Errorf("ready returned after %v; it must stop kubectl", d)
			}
		})
	}
}

// fakeKubectl puts script on PATH as kubectl and returns a run of workers
// worker and worker2 in the script's directory.
func fakeKubectl(t *testing.T, script string) *caseRun {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &caseRun{t: t, c: &kind.Cluster{Root: dir, Dir: dir, Workers: []string{"worker", "worker2"}, Manifests: "m.yaml"}}
}

// TestWaited checks that waited names the watch that broke, here that of
// the Pods before relay-3 was made, and still finds relay-3's claim.
func TestWaited(t *testing.T) {
	k := fakeKubectl(t, `#!/bin/sh
cd "$(dirname "$0")"
case "$*" in
*--watch*resourceclaims*)
	while kill -0 "$(cat pid)" 2>/dev/null; do sleep 0.05; done
	echo '{"object":{"metadata":{"resourceVersion":"77","ownerReferences":[{"name":"relay-3"}]}}}'
	exec sleep 60 ;;
*--watch*)
	echo $$ >pid
	echo '{"object":{"metadata":{"name":"relay-1"}}}'
	exit 1 ;;
*" pod relay-3") echo '{"spec":{"nodeName":"worker"},"status":{"resourceClaimStatuses":[{"resourceClaimName":"c3"}]}}' ;;
*" resourceclaim c3") echo '{"metadata":{"resourceVersion":"78"}}' ;;
esac
`)
	k.r, k.dir = &VariantRun{}, t.TempDir()
	pods, claims := k.watchRelays("voip-ns1")
	w := k.waited(pods, claims, "relay-3")
	if w.PodsWhole || !w.ClaimsWhole {
		t.Errorf("the Pod's watch whole %t and the claim's %t, want only the claim's", w.PodsWhole, w.ClaimsWhole)
	}
	if len(w.Pods) != 0 || len(w.Claims) != 1 || w.Claims[0].ResourceVersion != "77" {
		t.Errorf("versions of the Pod %v and of the claim %v, want none and 77", w.Pods, w.Claims)
	}
	if n, v := w.After.Pod.Spec.NodeName, w.After.Claim.ResourceVersion; n != "worker" || v != "78" {
		t.Errorf("then the Pod was on node %q and the claim at %q, want worker and 78", n, v)
	}
}

// steps runs K01 from the inventory on; relay-1 goes to first and
// relay-2 to other, and branch frees or adds a block on first.
func (k *caseRun) steps(first, other string, branch func(first string) []Observation) []Observation {
	c := check{kind: "k01-ready"}
	took, ok, err := k.ready()
	if err != nil {
		k.t.Fatal(err)
	}
	k.snapshot("1-inventory")
	if !ok {
		c.fail("the workers did not each publish one device without a taint in 120 s")
		return []Observation{c.done()}
	}
	if took > 10*time.Second {
		c.fail("the workers published their devices %d ms after the inventory, over 10 s", took.Milliseconds())
	}
	for _, rl := range []struct{ ns, name, input, node string }{{"voip-ns1", "relay-1", first, first}, {"voip-ns2", "relay-2", "", other}} {
		k.add(rl.ns, rl.name, rl.input)
		var r Relay
		took, ok := kind.WaitFor(300*time.Second, func() bool { r, _ = k.relay(rl.ns, rl.name); return ready(r.Pod) })
		if !ok {
			c.fail("%s was not Ready in 300 s", rl.name)
			return []Observation{c.done()}
		}
		if took > 60*time.Second {
			c.fail("%s was Ready %d ms after its input, over 60 s", rl.name, took.Milliseconds())
		}
		if r.Pod.Spec.NodeName != rl.node {
			c.fail("%s runs on %s, not on %s", rl.name, r.Pod.Spec.NodeName, rl.node)
		}
		for _, s := range r.Pod.Status.ContainerStatuses {
			id, _ := strings.CutPrefix(s.ContainerID, "containerd://")
			b, err := k.c.Exec(r.Pod.Spec.NodeName, "crictl", "inspect", id)
			if err != nil || s.Started == nil || !*s.Started {
				c.voidf("observation-requirement", "container %s of %s: started %v, crictl inspect: %v", s.Name, rl.name, s.Started, err)
				continue
			}
			k.save(runjson.ID(rl.name+"-"+s.Name), "container-state", "containers/"+rl.name+"-"+s.Name+".json", b)
		}
		// The relay's mount of its claim's directory; no one execs into a relay.
		b, err := k.c.Exec(rl.node, "cat", path.Join(files.ClaimsDir, string(r.Claim.UID), files.EndpointName))
		if err != nil {
			k.t.Fatal(err)
		}
		k.save(runjson.ID(rl.name+"-endpoint"), "container-state", "containers/"+rl.name+"-endpoint.json", b)
		e, err := files.DecodeEndpointJSON(b)
		if err != nil {
			k.t.Fatal(err)
		}
		k.bound = append(k.bound, Bound{Relay: r, Endpoint: e})
	}
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	k.slices = list.Items
	k.snapshot("2-running")
	running := c.done()
	pre, pending := k.wait(first)
	obs := append([]Observation{pre, pending, running}, branch(first)...)
	for i := range k.bound {
		k.bound[i].Record = k.records[k.bound[i].Pod.Spec.NodeName]
	}
	return append(obs, Consistency(k.bound, k.slices), NoDupTuple(k.bound))
}

// wait adds relay-3 under watches of voip-ns1 and judges, 60 s later,
// why it waits and what K01 started from.
func (k *caseRun) wait(first string) (pre, pending Observation) {
	pw, cw := k.watchRelays("voip-ns1")
	k.add("voip-ns1", "relay-3", "")
	time.Sleep(60 * time.Second) //nolint:forbidigo // the case judges the wait at 60 s
	w := k.waited(pw, cw, "relay-3")
	k.snapshot("3-pending")
	s := Setup{Want: map[string]string{"relay-1": first, "relay-2": "", "relay-3": ""}, Input: map[string]string{}}
	controlPlanes := k.state(&s)
	for _, rl := range []struct{ ns, name string }{{"voip-ns1", "relay-1"}, {"voip-ns2", "relay-2"}, {"voip-ns1", "relay-3"}} {
		if v, ok := k.relays(rl.ns)[rl.name]; ok {
			s.Input[rl.name] = v
		}
		r, ok := k.relay(rl.ns, rl.name)
		if !ok {
			k.t.Fatalf("%s or its claim is missing", rl.name)
		}
		s.Relays = append(s.Relays, r)
	}
	return Precondition(s), PendingReason(w, s.Relays[:2], len(k.c.Workers), controlPlanes)
}

// watchRelays starts watches of the Pods and claims of ns.
func (k *caseRun) watchRelays(ns string) (pods, claims *kind.Watch) {
	pods, err := k.c.Watch(filepath.Join(k.dir, "watches", "pods.json"), "pods", "-n", ns)
	if err != nil {
		k.t.Fatal(err)
	}
	claims, err = k.c.Watch(filepath.Join(k.dir, "watches", "claims.json"), "resourceclaims", "-n", ns)
	if err != nil {
		k.t.Fatal(err)
	}
	return pods, claims
}

// waited stops the watches of watchRelays, saves them and returns what
// they saw of Pod name and its claim.
func (k *caseRun) waited(pods, claims *kind.Watch, name string) Waiter {
	after, _ := k.relay("voip-ns1", name)
	w := Waiter{PodsWhole: pods.Stop(), ClaimsWhole: claims.Stop(), After: after}
	allPods, err := kind.Objects[corev1.Pod](pods.File)
	if err != nil {
		k.t.Fatal(err)
	}
	for _, p := range allPods {
		if p.Name == name {
			w.Pods = append(w.Pods, p)
		}
	}
	allClaims, err := kind.Objects[resourceapi.ResourceClaim](claims.File)
	if err != nil {
		k.t.Fatal(err)
	}
	w.Claims = claimsOf(allClaims, w.Pods, name)
	for i, f := range []string{pods.File, claims.File} {
		b, err := os.ReadFile(f)
		if err != nil {
			k.t.Fatal(err)
		}
		k.save(runjson.ID([]string{"watch-pods", "watch-claims"}[i]), "api-snapshot", "watches/"+filepath.Base(f), b)
	}
	return w
}

// state fills s with the inventory, the workers and every Pod, and
// returns the number of nodes that are not workers.
func (k *caseRun) state(s *Setup) int {
	var eos v1alpha1.EndpointOwnershipList
	var nodes corev1.NodeList
	var all corev1.PodList
	if err := errors.Join(k.get(&eos, "endpointownerships"), k.get(&nodes, "nodes"), k.get(&all, "pods", "-A")); err != nil {
		k.t.Fatal(err)
	}
	s.Records, s.Pods = eos.Items, all.Items
	for _, n := range nodes.Items {
		if slices.Contains(k.c.Workers, n.Name) {
			s.Workers = append(s.Workers, n)
		}
	}
	return len(nodes.Items) - len(s.Workers)
}

// del deletes relay-1 and judges how relay-3 takes its block on first:
// k01-del, k01-del-order and k01-no-recreate.
func (k *caseRun) del(first string) []Observation {
	del, norec := check{kind: "k01-del"}, check{kind: "k01-no-recreate"}
	old, ok1 := k.relay("voip-ns1", "relay-1")
	waiter, ok3 := k.relay("voip-ns1", "relay-3")
	if !ok1 || !ok3 || old.Claim.Status.Allocation == nil {
		k.t.Fatal("relay-1, relay-3 or a claim of theirs is missing")
	}
	device := old.Claim.Status.Allocation.Devices.Results[0].Device
	if _, err := k.c.Kubectl("delete", "-n", "voip-ns1", "pod/relay-1", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	var r Relay
	if _, ok := kind.WaitFor(300*time.Second, func() bool { r, _ = k.relay("voip-ns1", "relay-3"); return ready(r.Pod) }); !ok {
		del.fail("relay-3 was not Ready within 300 s of relay-1's delete")
	} else if got := r.Claim.Status.Allocation.Devices.Results[0].Device; r.Pod.Spec.NodeName != first || got != device {
		del.fail("relay-3 runs on %s with %s, not on %s with relay-1's %s", r.Pod.Spec.NodeName, got, first, device)
	}
	if r.Claim.UID != waiter.Claim.UID || r.Claim.UID == old.Claim.UID {
		norec.fail("relay-3's claim is %s, was %s before relay-1's delete and relay-1's is %s", r.Claim.UID, waiter.Claim.UID, old.Claim.UID)
	}
	// voip-controller's ledger keeps relay-1, so it never comes back.
	unread := 0
	var last error
	for range 15 {
		var p corev1.Pod
		err := k.get(&p, "-n", "voip-ns1", "pod", "relay-1")
		if err == nil && p.UID != old.Pod.UID {
			norec.fail("relay-1 was created again as %s", p.UID)
			break
		}
		if ok, _ := gone(err, "relay-1"); err != nil && !ok {
			unread, last = unread+1, err
		}
		time.Sleep(2 * time.Second) //nolint:forbidigo // reads relay-1 for 30 s
	}
	if unread > 0 {
		norec.voidf("observation-requirement", "%d reads of relay-1 failed, the last: %v", unread, last)
	}
	k.snapshot("4-deleted")
	k.records = k.logs()
	record := k.records[first]
	for _, e := range record {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == device && d.To == "Quarantined" {
			del.fail("%s was Quarantined in event %d", device, e.Seq)
		}
	}
	return []Observation{del.done(), DelOrder(record, device, string(waiter.Claim.UID)), norec.done()}
}

// metrics keeps a scrape of each dra-voip-node and voip-controller in
// metrics/, and judges metrics-served and cooling-read-to-cas. It asks for
// up to 60 s, and keeps the last try's error when metrics-served does not
// hold.
func (k *caseRun) metrics() {
	var s Scrapes
	var err error
	var o Observation
	if _, ok := kind.WaitFor(60*time.Second, func() bool {
		s, err = k.scrapes()
		o = MetricsServed(s, k.c.Workers)
		return o.Result == "holds"
	}); !ok {
		k.saveWaitError("wait-metrics", err)
	}
	for _, name := range slices.Sorted(maps.Keys(s.Texts)) {
		k.save(runjson.ID("metrics-"+name), "component-log", "metrics/"+name+".txt", s.Texts[name])
	}
	k.r.Observations = append(k.r.Observations, o)
	k.r.JudgeCooling(s.Texts)
}

// scrapes takes the metrics of each dra-voip-node and voip-controller, then
// lists the chart's Pods and the nodes. What it could not read is missing
// from it and in the error.
func (k *caseRun) scrapes() (Scrapes, error) {
	s := Scrapes{Loaded: append(slices.Clone(k.c.Images), k.c.Tests...)}
	var err error
	s.Texts, err = k.c.Metrics()
	var pods corev1.PodList
	var nodes corev1.NodeList
	err = errors.Join(err, k.get(&pods, "-n", "dra-voip-system", "pods"), k.get(&nodes, "nodes"))
	s.Pods, s.Nodes = pods.Items, nodes.Items
	return s, err
}

// endedLogs saves what previous-logs.sh writes about the containers that
// ended before a restart, and returns it by file name. When that fails the
// run is void, and the logs that can be read are still saved.
func (k *caseRun) endedLogs() map[string][]byte {
	dir := filepath.Join(k.dir, "logs", "previous")
	_, err := kind.Command(k.c.Root, "hack/lab/previous-logs.sh", dir, "kubectl", "--kubeconfig", filepath.Join(k.c.Dir, "kubeconfig"))
	files, readErr := os.ReadDir(dir)
	if err = errors.Join(err, readErr); err != nil {
		k.lost(fmt.Sprintf("the logs of ended containers: %v", err))
	}
	logs := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			k.t.Fatal(err)
		}
		k.save(runjson.ID("previous-"+strings.TrimSuffix(f.Name(), filepath.Ext(f.Name()))), "component-log", "logs/previous/"+f.Name(), b)
		logs[f.Name()] = b
	}
	return logs
}

// lost adds why to lostLogs, unless it is empty or there already.
func (k *caseRun) lost(why string) {
	if why != "" && !slices.Contains(k.lostLogs, why) {
		k.lostLogs = append(k.lostLogs, why)
	}
}

// lostLog reads dra-voip-node's Pod p again after its logs, and returns
// why a container's log is missing, if one is. ended is the number of
// logs read of ended containers.
func (k *caseRun) lostLog(p corev1.Pod, log []byte, ended int32) string {
	now := p
	// kubelet restarts no container of a Pod being deleted, which may be
	// gone by now.
	if p.DeletionTimestamp == nil {
		now = corev1.Pod{}
		if err := k.get(&now, "-n", p.Namespace, "pod", p.Name); err != nil {
			return fmt.Sprintf("Pod %s was not read again after its logs: %v", p.Name, err)
		}
	}
	if r, ok := k.judged[now.UID]; ok {
		k.lost(r.missed(now))
	}
	return LostLogs(now, log, ended)
}

// logRead is one read of a Pod's logs: when it ended, and how many ended
// containers' logs it had.
type logRead struct {
	at    time.Time
	ended int32
}

// missed returns why r lacks a container, by pod, a later read of its Pod:
// the API can show a restart later than kubectl logs does.
func (r logRead) missed(pod corev1.Pod) string {
	for _, c := range pod.Status.ContainerStatuses {
		if t := c.LastTerminationState.Terminated; t != nil && c.RestartCount > r.ended && t.FinishedAt.Time.Before(r.at) {
			return fmt.Sprintf("container %s of Pod %s ended at %s, before a judge's read of its log at %s, which had %d logs of ended containers",
				c.Name, pod.Name, t.FinishedAt.UTC().Format(time.TimeOnly), r.at.UTC().Format(time.TimeOnly), r.ended)
		}
	}
	return ""
}

// podLog returns what kubectl logs gives of Pod name of dra-voip-system. A
// restarted kubelet can register plugins before it knows its Pods.
func (k *caseRun) podLog(name string, args ...string) (b []byte, err error) {
	kind.WaitFor(60*time.Second, func() bool {
		b, err = k.c.Kubectl(append([]string{"logs", "-n", "dra-voip-system", name}, args...)...)
		return !kubeletMissesPod(err)
	})
	return b, err
}

// logs saves the logs, and returns the event records of dra-voip-node by
// node for a judge.
func (k *caseRun) logs() map[string][]events.Event { return k.logsAs("") }

// logsAs does what logs does, and saves with saveLogs' prefix: a later read
// does not make up for what these records lack.
func (k *caseRun) logsAs(prefix string) map[string][]events.Event {
	records := k.saveLogs(prefix)
	for _, uid := range slices.Sorted(maps.Keys(k.unread)) {
		k.lost(k.unread[uid])
	}
	k.judged = maps.Clone(k.reads)
	return records
}

// saveLogs saves the logs of voip-controller, of dra-voip-node and kubelet
// on each worker as logs/PREFIXname-node.log, and those of the containers
// outside kube-* that ended before a restart. dra-voip-node's log has them
// first. It returns what logs does.
func (k *caseRun) saveLogs(prefix string) map[string][]events.Event {
	var pods corev1.PodList
	if err := k.get(&pods, "-n", "dra-voip-system", "pods"); err != nil {
		k.t.Fatal(err)
	}
	var ds appsv1.DaemonSet
	if err := k.get(&ds, "-n", "dra-voip-system", "daemonset", "dra-voip-node"); err != nil {
		k.lost(fmt.Sprintf("DaemonSet dra-voip-node was not read: %v", err))
	} else {
		for _, why := range k.first.lost(ds, pods.Items) {
			k.lost(why)
		}
	}
	logs, errs := make([][]byte, len(pods.Items)), make([]error, len(pods.Items))
	for i, p := range pods.Items {
		logs[i], errs[i] = k.podLog(p.Name, "--all-containers")
	}
	at := time.Now()
	// podLog waited until kubelet knew the Pods.
	ended := k.endedLogs()
	records := map[string][]events.Event{}
	for i, p := range pods.Items {
		// A container that never ran has no log; its record stays empty.
		b, err := logs[i], errs[i]
		if err != nil {
			k.t.Log(err)
		}
		if p.Labels["app.kubernetes.io/name"] == "dra-voip-node" {
			k.first.see(p)
			var before []byte
			var n int32
			for _, c := range p.Status.ContainerStatuses {
				for i := range c.RestartCount {
					if l, ok := ended[fmt.Sprintf("%s-%s-%s-%d.log", p.Namespace, p.Name, c.Name, i+1)]; ok {
						before, n = append(before, l...), n+1
					}
				}
			}
			read := b
			if err != nil {
				read = nil // what kubectl gave may be cut
			}
			why := k.lostLog(p, read, n)
			// Some judges read the record from the file.
			b = slices.Concat(before, b)
			if records[p.Spec.NodeName], err = ReadEvents(bytes.NewReader(b)); err != nil {
				why = strings.TrimPrefix(fmt.Sprintf("%s; the log of Pod %s: %v", why, p.Name, err), "; ")
			}
			if k.unread == nil {
				k.unread, k.reads = map[types.UID]string{}, map[types.UID]logRead{}
			}
			k.unread[p.UID], k.reads[p.UID] = why, logRead{at, n}
			k.r.NoteSelfChecks(p.Spec.NodeName, records[p.Spec.NodeName])
		}
		name := prefix + p.Labels["app.kubernetes.io/name"] + "-" + p.Spec.NodeName
		k.save(runjson.ID(name), "component-log", "logs/"+name+".log", b)
	}
	for _, w := range k.c.Workers {
		b, err := k.c.Exec(w, "journalctl", "-u", "kubelet", "--no-pager", "-o", "short-precise")
		if err != nil {
			k.t.Fatal(err)
		}
		name := prefix + "kubelet-" + w
		k.save(runjson.ID(name), "component-log", "logs/"+name+".log", b)
	}
	return records
}
