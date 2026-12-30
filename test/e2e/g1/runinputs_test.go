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
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// named gives r's Pod and claim the names they have in namespace ns, and
// puts the Pod on node.
func named(r Relay, ns, node string) Relay {
	r.Claim.Namespace, r.Claim.Name = ns, r.Pod.Name+"-endpoint"
	r.Claim.OwnerReferences = []metav1.OwnerReference{{UID: r.Pod.UID}}
	r.Pod.Namespace, r.Pod.Spec.NodeName = ns, node
	r.Pod.Status.ResourceClaimStatuses = []corev1.PodResourceClaimStatus{{Name: "endpoint", ResourceClaimName: &r.Claim.Name}}
	return r
}

// list is a snapshot of objects and of the objects in slices of them.
func list(t *testing.T, objects ...any) string {
	t.Helper()
	items := []json.RawMessage{}
	var put func(v reflect.Value)
	put = func(v reflect.Value) {
		if v.Kind() == reflect.Slice {
			for i := range v.Len() {
				put(v.Index(i))
			}
			return
		}
		items = append(items, json.RawMessage(strings.Replace(encoded(t, v.Interface()), "{", `{"kind":"`+v.Type().Name()+`",`, 1)))
	}
	for _, o := range objects {
		put(reflect.ValueOf(o))
	}
	return `{"items":` + encoded(t, items) + `}`
}

// watchOf is the file of a watch that saw objects.
func watchOf[T any](t *testing.T, objects []T) string {
	t.Helper()
	var b strings.Builder
	for _, o := range objects {
		b.WriteString(`{"type":"MODIFIED","object":` + encoded(t, o) + "}\n")
	}
	return b.String()
}

func logOf(t *testing.T, record []events.Event) string {
	t.Helper()
	var b strings.Builder
	for _, e := range record {
		b.WriteString(events.Prefix + encoded(t, e) + "\n")
	}
	return b.String()
}

// endpointJSON is the endpoint.json of a relay on kind, and gate its
// gateIngress.
const endpointJSON = `{"advertisedIP":"10.89.0.4","authority":"dra","claimUID":"e16eca77-988b-44a2-85c1-6a81e8cc8ca2","deviceName":"ep-0ec34ac01d8d65025bc530b5",` +
	`"gateIngress":{"bindIP":"10.89.0.4","port":25001,"transport":"UDP"},"kamailioSetID":1,"localIP":"10.89.0.4","mediaFirst":20000,"mediaLast":20255,"realm":"demo",` +
	`"relayBackend":{"bindIP":"127.0.0.1","port":26001,"transport":"TCP"},"schemaVersion":1}`

var gate = files.EndpointListener{BindIP: "10.89.0.4", Port: 25001, Transport: "UDP"}

// readsBack wants input to read want from content, and an error without
// any one of the files.
func readsBack[T any](t *testing.T, content map[string]string, input func(*runFiles) T, want T) {
	t.Helper()
	dir := saveAll(t, content)
	reads(t, dir, input, want)
	for path := range content {
		if err := os.Rename(filepath.Join(dir, path), filepath.Join(dir, "gone")); err != nil {
			t.Fatal(err)
		}
		f := &runFiles{dir: dir}
		if input(f); !os.IsNotExist(f.err) {
			t.Errorf("without %s: got %v, want that it does not exist", path, f.err)
		}
		if err := os.Rename(filepath.Join(dir, "gone"), filepath.Join(dir, path)); err != nil {
			t.Fatal(err)
		}
	}
}

func reads[T any](t *testing.T, dir string, input func(*runFiles) T, want T) {
	t.Helper()
	f := &runFiles{dir: dir}
	got := input(f)
	// Only the objects of a snapshot have a kind.
	kind := regexp.MustCompile(`"kind":"[A-Z]\w+",`)
	if g, w := kind.ReplaceAllString(encoded(t, got), ""), encoded(t, want); f.err != nil || g != w {
		t.Errorf("read %s, %v, want %s", g, f.err, w)
	}
}

// sharedRun returns s with the names its objects have on a cluster, and the
// files of a watch-negative run that saw it.
func sharedRun(t *testing.T, s Shared) (Shared, map[string]string) {
	t.Helper()
	relay := named(running("relay-1", "", ""), "voip-ns1", s.Node)
	s.Second.Namespace = "voip-ns1"
	s.Before.ObjectMeta = relay.Claim.ObjectMeta
	s.Before.UID, s.Gate = "c1", gate
	for i := range s.Claims {
		s.Claims[i].ObjectMeta = s.Before.ObjectMeta
	}
	s.After = *s.Claims[len(s.Claims)-1].DeepCopy()
	s.After.ResourceVersion = "99"
	other := *s.Before.DeepCopy()
	other.OwnerReferences[0].UID = "other-pod"
	return s, map[string]string{
		"bindings-left.txt":                    "validatingadmissionpolicybinding.admissionregistration.k8s.io/other.dra.voip\n",
		"end.json":                             encoded(t, s.End),
		"snapshots/1-running.json":             list(t, relay.Pod, s.Before),
		"snapshots/2-shared.json":              list(t, relay.Pod, s.After, s.Second, s.Slices, s.Quarantines, s.Events),
		"watches/claims.json":                  watchOf(t, append(s.Claims[:len(s.Claims):len(s.Claims)], other)),
		"watches/claims.watch.json":            `{"whole":true}`,
		"logs/kubelet-worker-iso.log":          s.Journal,
		"logs/dra-voip-node-worker.log":        "I1210 starting\n" + logOf(t, s.Record),
		"logs/dra-voip-node-before-second.log": logOf(t, s.Record[:s.Mark.Seq]),
		"containers/relay-1-endpoint.json":     endpointJSON,
	}
}

func TestSharedInput(t *testing.T) {
	want, content := sharedRun(t, quarantined())
	readsBack(t, content, sharedInput, want)
	content["watches/claims.watch.json"] = `{"whole":false}`
	want.Whole = false
	readsBack(t, content, sharedInput, want)
	want.Unbound = false
	content["bindings-left.txt"] += "validatingadmissionpolicybinding.admissionregistration.k8s.io/relay-pods.dra.voip\n"
	readsBack(t, content, sharedInput, want)
}

func TestAdminInput(t *testing.T) {
	want := admin()
	relay := named(running("admin", "", ""), "voip-ns1", "worker2")
	want.Claim.ObjectMeta = relay.Claim.ObjectMeta
	want.Claim.UID = "c2"
	content := map[string]string{
		"bindings-left.txt":                   "validatingadmissionpolicybinding.admissionregistration.k8s.io/other.dra.voip\n",
		"namespace.json":                      `{"metadata":{"labels":{"resource.kubernetes.io/admin-access":"true"}}}`,
		"rolebinding.json":                    `{"subjects":[{"kind":"ServiceAccount","namespace":"dra-voip-system","name":"dra-voip-node"}]}`,
		"snapshots/2-admin.json":              list(t, relay.Pod, want.Claim),
		"logs/dra-voip-node-worker2.log":      logOf(t, want.Record),
		"logs/dra-voip-node-before-admin.log": logOf(t, want.Record[:want.Mark.Seq]),
	}
	readsBack(t, content, adminInput, want)
	content["namespace.json"], content["rolebinding.json"] = "{}", "{}"
	want.Labeled, want.Bound = false, false
	readsBack(t, content, adminInput, want)
}

// TestAdminInputNoNode has an admin Pod that was never scheduled, while a
// block of the node that has its claim's pool went to Prepared.
func TestAdminInputNoNode(t *testing.T) {
	a := admin()
	relay := named(Relay{Pod: running("admin", "", "").Pod, Claim: a.Claim}, "voip-ns1", "")
	a.Record = append(a.Record, record("a", "", "b", "", "c", "", "block-state", `{"block":"b0","from":"Available","to":"Prepared"}`)[3])
	for name, want := range map[string]runjson.JudgmentResult{"allocated": "fail", "not allocated": "void"} {
		cl := *relay.Claim.DeepCopy()
		if want == "void" {
			cl.Status.Allocation = nil
		}
		f := &runFiles{dir: saveAll(t, map[string]string{
			"bindings-left.txt":                   "x/other.dra.voip\n",
			"namespace.json":                      `{"metadata":{"labels":{"resource.kubernetes.io/admin-access":"true"}}}`,
			"rolebinding.json":                    `{"subjects":[{"kind":"ServiceAccount","namespace":"dra-voip-system","name":"dra-voip-node"}]}`,
			"snapshots/2-admin.json":              list(t, relay.Pod, cl, slice("worker2", "worker2", "b0"), slice("worker", "worker", "a0")),
			"logs/dra-voip-node-worker2.log":      logOf(t, a.Record),
			"logs/dra-voip-node-before-admin.log": logOf(t, a.Record[:a.Mark.Seq]),
		})}
		if o := AdminPrepare(adminInput(f)); f.err != nil || o.Result != want {
			t.Errorf("%s: got %v and %s %q, want %s", name, f.err, o.Result, o.Reasons, want)
		}
	}
}

func TestTwiceInput(t *testing.T) {
	want := twice()
	want.Pod.UID = "twice-uid"
	relay := named(Relay{Pod: want.Pod, Claim: want.Claim}, "voip-ns1", "worker2")
	want.Pod, want.Claim, want.Gate = relay.Pod, relay.Claim, gate
	want.Quarantines = quarantined().Quarantines
	content := map[string]string{
		"bindings-left.txt":                   "validatingadmissionpolicybinding.admissionregistration.k8s.io/other.dra.voip\n",
		"snapshots/2-twice.json":              list(t, want.Pod, want.Claim, want.Epochs, want.Quarantines),
		"logs/dra-voip-node-worker2.log":      logOf(t, want.Record),
		"logs/dra-voip-node-before-twice.log": logOf(t, want.Record[:want.Mark.Seq]),
		"containers/twice-endpoint.json":      endpointJSON,
	}
	readsBack(t, content, twiceInput, want)
	want.At, content["twice-at.txt"] = time.Unix(1000, 5).UTC(), "1970-01-01T00:16:40.000000005Z\n"
	reads(t, saveAll(t, content), twiceInput, want)
}

func TestAt(t *testing.T) {
	f := &runFiles{dir: saveAll(t, map[string]string{"cut.txt": "1970-01-01T00:16"})}
	if at := f.at("none.txt"); !at.IsZero() || f.err != nil {
		t.Errorf("no file: %v, %v, want no time and no error", at, f.err)
	}
	if at := f.at("cut.txt"); !at.IsZero() || f.err == nil {
		t.Errorf("a cut time: %v, %v, want no time and an error", at, f.err)
	}
}

func TestAddedInput(t *testing.T) {
	want := added()
	relays := []Relay{named(want.Before[0], "voip-ns1", "worker"), named(want.Before[1], "voip-ns2", "worker2")}
	want.Before, want.After, want.Waiter = relays, relays, named(want.Waiter, "voip-ns1", "worker")
	want.Endpoints = [2]map[string]string{
		{"relay-1": "559aead08264d5795d3909718cdd05abd49572e84fe55590eef31a88a08fdffd", "relay-2": "df7e70e5021544f4834bbee64a9e3789febc4be81470df629cad6ddb03320a5c"},
		{"relay-1": "559aead08264d5795d3909718cdd05abd49572e84fe55590eef31a88a08fdffd"},
	}
	dir := saveAll(t, map[string]string{
		"record-added.json":                           `{"spec":{"owners":[{"nodeName":"worker2"},{"nodeName":"worker"}]}}`,
		"snapshots/3-pending.json":                    list(t, relays[0].Pod, relays[0].Claim, relays[1].Pod, relays[1].Claim, want.SlicesBefore),
		"snapshots/4-added.json":                      list(t, relays[0].Pod, relays[0].Claim, relays[1].Pod, relays[1].Claim, want.Waiter.Pod, want.Waiter.Claim, want.SlicesAfter),
		"watches/slices.json":                         watchOf(t, want.Watched),
		"watches/slices.watch.json":                   `{"whole":true}`,
		"logs/dra-voip-node-worker.log":               logOf(t, want.Record),
		"containers/relay-1-endpoint-before-add.json": "A",
		"containers/relay-2-endpoint-before-add.json": "B",
		"containers/relay-1-endpoint-after-add.json":  "A",
	})
	reads(t, dir, addedInput, want)
}
