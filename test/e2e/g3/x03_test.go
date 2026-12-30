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

package g3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func relayPod(ns, name, uid, node string) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("u-" + uid)}, Spec: corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "relay", ContainerID: "c-" + uid}}}}
}

// nodeSeen is a node that was Ready throughout and had the image.
func nodeSeen() *g1.Return {
	return &g1.Return{Nodes: []corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "cp"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}},
		Whole: true, Image: true, Pod: true}
}

// controllerPod is a Ready voip-controller Pod named after uid, on cp.
func controllerPod(uid string, restarts int32) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "vc-" + uid, UID: types.UID("u-" + uid)}, Spec: corev1.PodSpec{NodeName: "cp"},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "controller", RestartCount: restarts}}}}
}

// lease is voip-controller's Lease held by holder.
func lease(holder string) []coordinationv1.Lease {
	return []coordinationv1.Lease{{ObjectMeta: metav1.ObjectMeta{Name: "voip-controller"}, Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder}}}
}

func cluster(controller corev1.Pod) Cluster {
	return Cluster{
		Controllers: []corev1.Pod{controller},
		Relays:      []corev1.Pod{relayPod("voip-ns1", "relay-1", "1", "w"), relayPod("voip-ns2", "relay-2", "2", "w2"), relayPod("voip-ns1", "relay-3", "3", "")},
		Ledgers: []corev1.ConfigMap{{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns1"}, Data: map[string]string{"relay-1": "u-1"}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns2"}, Data: map[string]string{"relay-2": "u-2"}}},
		Epochs: []v1alpha1.RelayEpoch{{ObjectMeta: metav1.ObjectMeta{Name: "re-1"}, Spec: v1alpha1.RelayEpochSpec{Epoch: "e1"}}},
		Slices: []resourceapi.ResourceSlice{{Spec: resourceapi.ResourceSliceSpec{Devices: []resourceapi.Device{{Name: "b1",
			Taints: []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Starting"}}}}}}},
	}
}

// restart is a sigkill run: voip-controller's container restarted 20 s
// into a call of 60 s, and nothing else changed.
func restart() Restart {
	start := time.Unix(1000, 0)
	r := Restart{Variant: "sigkill", Before: cluster(controllerPod("c", 0)), After: cluster(controllerPod("c", 1)),
		Marks:  map[string]time.Time{"restart": start.Add(20 * time.Second), "controller-ready": start.Add(25 * time.Second)},
		Return: nodeSeen()}
	r.Call.Start, r.Call.End = start, start.Add(65*time.Second)
	r.Call.NGRequests = []runjson.NGRequest{{At: start.Add(time.Second), Command: "answer"}, {At: start.Add(60 * time.Second), Command: "delete"}}
	r.Call.CaptureHealth = []runjson.CaptureHealth{wholeBridge(start.Add(60 * time.Second))}
	r.Call.Smoke = []runjson.SmokeCheck{{Name: "run", OK: true}}
	r.Log = `level=WARN msg="witness source none: witnesses cover no Kamailio dialogs, so production must not use it"` + "\n"
	return r
}

// neverReady returns a run whose new voip-controller crashes in a loop, and
// one whose new Pod never starts.
func neverReady() (looping, pending Restart) {
	looping, pending = restart(), restart()
	delete(looping.Marks, "controller-ready")
	delete(pending.Marks, "controller-ready")
	looping.After.Controllers[0].Status.Conditions[0].Status = corev1.ConditionFalse
	pending.Variant, pending.Log = "sigterm", ""
	pending.After.Controllers = []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "vc-d", UID: "u-d"}, Spec: corev1.PodSpec{NodeName: "cp"}}}
	return looping, pending
}

func TestControllerWorks(t *testing.T) {
	looping, pending := neverReady()
	unread := restart()
	unread.Log = ""
	cut := restart()
	cut.Log = "level=INFO msg=started\nunable to retrieve container logs for containerd://c"
	silent := restart()
	silent.Log = "level=INFO msg=started\n"
	leads := restart()
	leads.After.Leases, leads.Log = lease("vc-c"), "level=INFO msg=leading lease=dra-voip-system/voip-controller identity=vc-c\n"
	waits := restart()
	waits.After.Leases = lease("vc-c")
	other := restart()
	other.After.Leases, other.Log = lease("vc-b"), leads.Log
	otherUnread := restart()
	otherUnread.After.Leases, otherUnread.Log = lease("vc-b"), ""
	unheld := restart()
	unheld.After.Leases, unheld.Log = lease(""), leads.Log
	unheld.After.Leases[0].Spec.HolderIdentity = nil
	unrelated := restart()
	unrelated.After.Leases = []coordinationv1.Lease{{ObjectMeta: metav1.ObjectMeta{Name: "another"}}}
	unreadLeases := restart()
	unreadLeases.After.Unread, unreadLeases.Log = map[string]bool{"leases": true}, leads.Log
	gone := restart()
	gone.After.Controllers = nil
	away, _ := neverReady()
	away.Return.Nodes[0].Status.Conditions[0].Status = corev1.ConditionUnknown
	_, unscheduled := neverReady()
	unscheduled.After.Controllers[0].Spec.NodeName = ""
	_, unwatched := neverReady()
	unwatched.Return = nil
	idle := restart()
	idle.Log, idle.Return = silent.Log, nil
	for _, tt := range []struct {
		name string
		r    Restart
		want runjson.JudgmentResult
	}{
		{name: "witnesses of source none", r: restart(), want: "holds"},
		{name: "not Ready again", r: looping, want: "fail"},
		{name: "the new Pod is Pending", r: pending, want: "fail"},
		{name: "no log", r: unread, want: "void"},
		{name: "a log that kubelet read in part", r: cut, want: "void"},
		{name: "no line of the new process at work", r: silent, want: "fail"},
		{name: "the new process leads", r: leads, want: "holds"},
		{name: "a Lease, and no leading line", r: waits, want: "fail"},
		{name: "the Lease is another Pod's", r: other, want: "fail"},
		{name: "the Lease is another Pod's, no log", r: otherUnread, want: "fail"},
		{name: "the Lease has no holder", r: unheld, want: "fail"},
		{name: "a Lease that is not voip-controller's", r: unrelated, want: "holds"},
		{name: "the Leases were not read", r: unreadLeases, want: "holds"},
		{name: "no Pod", r: gone, want: "void"},
		{name: "not Ready again on a node that was not Ready", r: away, want: "void"},
		{name: "the new Pod is on no node", r: unscheduled, want: "void"},
		{name: "nothing was seen of the new Pod's node", r: unwatched, want: "void"},
		{name: "Ready with no line at work, and nothing seen of its node", r: idle, want: "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ControllerWorks(tt.r); got.Result != tt.want {
				t.Errorf("ControllerWorks() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestX03Precondition(t *testing.T) {
	term := restart()
	term.Variant, term.After.Controllers = "sigterm", []corev1.Pod{controllerPod("d", 0)}
	kept := restart()
	kept.After.Controllers = kept.Before.Controllers
	late := restart()
	late.Marks["controller-ready"] = late.Call.Start.Add(62 * time.Second)
	smoke := restart()
	smoke.Call.Smoke = append(smoke.Call.Smoke, runjson.SmokeCheck{Name: "capture drops"})
	tone := restart()
	tone.Call.Smoke = append(tone.Call.Smoke, runjson.SmokeCheck{Name: "ua-b tone"})
	unchecked := restart()
	unchecked.Call.Smoke = nil
	looping, pending := neverReady()
	slow := restart()
	delete(slow.Marks, "controller-ready")
	again := restart()
	again.Variant = "sigterm"
	moved := restart()
	moved.After.Controllers = []corev1.Pod{controllerPod("d", 1)}
	unknown := restart()
	unknown.Variant = "sighup"
	tests := []struct {
		name string
		r    Restart
		want runjson.JudgmentResult
	}{
		{name: "sigkill restarts the container", r: restart(), want: "holds"},
		{name: "sigterm makes a new Pod", r: term, want: "holds"},
		{name: "no restart", r: kept, want: "void"},
		{name: "ready after the delete, before run.json's end", r: late, want: "void"},
		{name: "a capture check failed", r: smoke, want: "holds"},
		{name: "the callee heard no tone", r: tone, want: "holds"},
		{name: "no smoke check", r: unchecked, want: "holds"},
		{name: "not Ready again", r: looping, want: "holds"},
		{name: "Ready after the wait for it", r: slow, want: "void"},
		{name: "the new Pod is Pending", r: pending, want: "holds"},
		{name: "sigterm, and the Pod is the same", r: again, want: "void"},
		{name: "sigkill, and the Pod is new", r: moved, want: "void"},
		{name: "an unknown variant", r: unknown, want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := X03Precondition(tt.r); got.Result != tt.want {
				t.Errorf("X03Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestRelaysKept(t *testing.T) {
	recreated := restart()
	recreated.After.Relays = append(recreated.After.Relays[:1:1], relayPod("voip-ns2", "relay-2", "9", "w2"), relayPod("voip-ns1", "relay-3", "3", ""))
	placed := restart()
	placed.After.Relays = append(placed.After.Relays[:2:2], relayPod("voip-ns1", "relay-3", "3", "w"))
	forgot := restart()
	forgot.After.Ledgers = forgot.After.Ledgers[:1]
	restarted := restart()
	restarted.After.Relays[0].Status.ContainerStatuses[0].RestartCount = 1
	replaced := restart()
	replaced.After.Relays[0].Status.ContainerStatuses[0].ContainerID = "c-9"
	gone := restart()
	gone.Before.Relays, gone.After.Relays = gone.Before.Relays[:2], gone.After.Relays[:2]
	unread := restart()
	unread.Before.Unread, unread.Before.Relays = map[string]bool{"relays": true}, nil
	tests := []struct {
		name string
		r    Restart
		want runjson.JudgmentResult
	}{
		{name: "kept", r: restart(), want: "holds"},
		{name: "relay-2 made again", r: recreated, want: "fail"},
		{name: "relay-3 placed", r: placed, want: "fail"},
		{name: "a ledger gone", r: forgot, want: "fail"},
		{name: "relay-1's container restarted", r: restarted, want: "fail"},
		{name: "relay-1's container replaced", r: replaced, want: "fail"},
		{name: "no relay-3", r: gone, want: "fail"},
		{name: "the relay Pods before were not read", r: unread, want: "holds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RelaysKept(tt.r); got.Result != tt.want {
				t.Errorf("RelaysKept() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestBlocksKept(t *testing.T) {
	freed := restart()
	freed.After.Slices = []resourceapi.ResourceSlice{{Spec: resourceapi.ResourceSliceSpec{Devices: []resourceapi.Device{{Name: "b1"}}}}}
	quarantined := restart()
	quarantined.After.Quarantines = []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"}, Spec: v1alpha1.BlockQuarantineSpec{Block: "b1"}}}
	empty := restart()
	empty.Before, empty.After = Cluster{}, Cluster{}
	raised := restart()
	raised.After.Epochs[0].Spec.Epoch = "e2"
	unread := restart()
	unread.Before.Quarantines, unread.After.Unread = quarantined.After.Quarantines, map[string]bool{"blockquarantines": true}
	tests := []struct {
		name string
		r    Restart
		want runjson.JudgmentResult
	}{
		{name: "kept", r: restart(), want: "holds"},
		{name: "freed", r: freed, want: "fail"},
		{name: "quarantined", r: quarantined, want: "fail"},
		{name: "nothing read", r: empty, want: "void"},
		{name: "the epoch changed", r: raised, want: "fail"},
		{name: "the quarantines after were not read", r: unread, want: "holds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := BlocksKept(tt.r); got.Result != tt.want {
				t.Errorf("BlocksKept() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// Without a whole list of the BlockQuarantines on either side,
// x03-blocks-kept is void, also beside a quarantine in the other list, or
// fails for what else changed.
func TestX03NoQuarantineItems(t *testing.T) {
	found := []v1alpha1.BlockQuarantine{bq("q1", "w", "b1", "UnplannedEnd")}
	for _, when := range []string{"before", "after"} {
		for _, tc := range []struct {
			name   string
			change func(*Restart)
			want   runjson.JudgmentResult
		}{
			{"nothing else", func(*Restart) {}, "void"},
			{"a quarantine in the other list", func(r *Restart) { r.Before.Quarantines, r.After.Quarantines = found, found }, "void"},
			{"no RelayEpoch after", func(r *Restart) { r.After.Epochs = nil }, "fail"},
		} {
			for _, list := range []string{"{}", `{"kind":"List","items":null}`} {
				r := restart()
				tc.change(&r)
				dir := writeX03(t, r)
				writeFile(t, filepath.Join(dir, "blockquarantines-"+when+".json"), list)
				obs, err := X03(dir)
				i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "x03-blocks-kept" })
				if err != nil || i < 0 || obs[i].Result != tc.want || strings.Contains(fmt.Sprint(obs[i].Reasons), dir) {
					t.Errorf("X03() with the list %s %s, %s = %+v, %v, want x03-blocks-kept %s, without the directory", list, when, tc.name, obs, err, tc.want)
				}
			}
		}
	}
}

// A list without items hides no change that it would show.
func TestX03NoItems(t *testing.T) {
	other := "vc-old"
	for _, tc := range []struct {
		file, kind string
		change     func(*Restart)
	}{
		{"relayepochs-before.json", "x03-blocks-kept", func(r *Restart) { r.After.Epochs = nil }},
		{"resourceslices-before.json", "x03-blocks-kept", func(r *Restart) { r.After.Slices = nil }},
		{"leases-after.json", "x03-controller-works", func(r *Restart) {
			r.After.Leases = []coordinationv1.Lease{{ObjectMeta: metav1.ObjectMeta{Name: "voip-controller"}, Spec: coordinationv1.LeaseSpec{HolderIdentity: &other}}}
		}},
		{"ledgers-after.json", "x03-relays-kept", func(r *Restart) { r.After.Ledgers = r.After.Ledgers[:1] }},
		{"controller-after.json", "x03-controller-works", func(r *Restart) {
			r.After.Controllers[0].Status.Conditions[0].Status = corev1.ConditionFalse
		}},
	} {
		r := restart()
		tc.change(&r)
		dir := writeX03(t, r)
		for _, list := range []string{"whole", "{}", `{"kind":"List","items":null}`} {
			want := runjson.JudgmentResult("fail")
			if list != "whole" {
				want = "void"
				writeFile(t, filepath.Join(dir, tc.file), list)
			}
			obs, err := X03(dir)
			i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == tc.kind })
			if err != nil || i < 0 || obs[i].Result != want || want == "void" && !strings.Contains(fmt.Sprint(obs[i].Reasons), tc.file) {
				t.Errorf("X03() with %s %q = %+v, %v, want %s %s", tc.file, list, obs, err, tc.kind, want)
			}
		}
	}
}

// writeCluster writes the lists of cluster_state in demo.sh for c at when.
func writeCluster(t *testing.T, dir, when string, c Cluster) {
	t.Helper()
	for name, items := range map[string]any{"controller": c.Controllers, "leases": c.Leases, "relays": c.Relays, "ledgers": c.Ledgers, "relayepochs": c.Epochs,
		"resourceslices": c.Slices, "blockquarantines": c.Quarantines, "resourceclaims": c.Claims, "relayobjects": c.Objects} {
		b, err := json.Marshal(map[string]any{"kind": "List", "items": items})
		if err != nil {
			t.Fatal(err)
		}
		b = bytes.Replace(b, []byte(`{"items":null`), []byte(`{"items":[]`), 1)
		if err := os.WriteFile(filepath.Join(dir, name+"-"+when+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// returnFiles are the files of nodes_watch and nodes_unwatch for r.
func returnFiles(t *testing.T, r *g1.Return) map[string]string {
	t.Helper()
	if r == nil {
		return nil
	}
	out := map[string]string{"image-nodes.txt": "other\n", "nodes-watch.json": ""}
	if r.Image {
		out["image-nodes.txt"] += "cp\n"
	}
	if r.Whole {
		out["nodes-whole"] = ""
	}
	for _, n := range r.Nodes {
		b, err := json.Marshal(map[string]any{"type": "MODIFIED", "object": n})
		if err != nil {
			t.Fatal(err)
		}
		out["nodes-watch.json"] += string(b) + "\n"
	}
	return out
}

// writeX03 writes the files of x03.sh for r.
func writeX03(t *testing.T, r Restart) string {
	t.Helper()
	dir := t.TempDir()
	writeCluster(t, dir, "before", r.Before)
	writeCluster(t, dir, "after", r.After)
	if err := os.MkdirAll(filepath.Join(dir, "call"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "call", "run.json"), wholeRun(t, r.Call), 0o644); err != nil {
		t.Fatal(err)
	}
	var marks strings.Builder
	for name, at := range r.Marks {
		fmt.Fprintf(&marks, "%s\t%d.%09d\n", name, at.Unix(), at.Nanosecond())
	}
	files := map[string]string{"variant": r.Variant + "\n", "marks.tsv": marks.String(), "controller-after.log": r.Log}
	maps.Copy(files, returnFiles(t, r.Return))
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestX03(t *testing.T) {
	r := restart()
	r.Call.Directions = []runjson.Direction{{From: "ua-a", To: "ua-b", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}},
		{From: "ua-b", To: "ua-a", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}}}
	obs, err := X03(writeX03(t, r))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range obs {
		if o.Result != "holds" {
			t.Errorf("%s = %s %q, want holds", o.Kind, o.Result, o.Reasons)
		}
	}
	// A run from before cluster_state wrote the ResourceClaims.
	dir := writeX03(t, r)
	for _, when := range []string{"before", "after"} {
		if err := os.Remove(filepath.Join(dir, "resourceclaims-"+when+".json")); err != nil {
			t.Fatal(err)
		}
	}
	if obs, err = X03(dir); err != nil || verdict(obs) != "PASS" {
		t.Errorf("X03() of a run without ResourceClaims = %s, %v, want PASS", verdict(obs), err)
	}
	dir = writeX03(t, r)
	withoutLost(t, filepath.Join(dir, "call", "run.json"))
	if obs, err = X03(dir); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("X03() with a run.json without lost = %s, %v, want INVALID", verdict(obs), err)
	}
	r.Call.Smoke = append(r.Call.Smoke, runjson.SmokeCheck{Name: "ua-b tone"})
	if obs, err = X03(writeX03(t, r)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() of a call without the callee's tone = %s, %v, want FAIL", verdict(obs), err)
	}
	r.Call.Smoke = []runjson.SmokeCheck{{Name: "capture drops"}}
	if obs, err = X03(writeX03(t, r)); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("X03() of a capture with drops = %s, %v, want INVALID", verdict(obs), err)
	}
	r.After.Leases = lease("vc-b")
	if obs, err = X03(writeX03(t, r)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() with the Lease held by another Pod = %s, %v, want FAIL", verdict(obs), err)
	}
	r.Marks["restart"] = r.Call.End.Add(time.Second)
	if obs, err = X03(writeX03(t, r)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() of a restart after the call, with the Lease held by another Pod = %s, %v, want FAIL", verdict(obs), err)
	}
	r.After.Leases = nil
	if obs, err = X03(writeX03(t, r)); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("X03() of a restart after the call = %s, %v, want INVALID", verdict(obs), err)
	}
	r.Call.Smoke = []runjson.SmokeCheck{{Name: "ua-b tone"}}
	if obs, err = X03(writeX03(t, r)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() of a restart after a call without the callee's tone = %s, %v, want FAIL", verdict(obs), err)
	}
	r, _ = neverReady()
	if obs, err = X03(writeX03(t, r)); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() of a voip-controller never Ready again = %s, %v, want FAIL", verdict(obs), err)
	}
	dir = writeX03(t, r)
	if err := os.Remove(filepath.Join(dir, "nodes-whole")); err != nil {
		t.Fatal(err)
	}
	if obs, err = X03(dir); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("X03() of a voip-controller never Ready again, the watch of its node cut = %s, %v, want INVALID", verdict(obs), err)
	}
	dir = writeX03(t, r)
	if err := os.Remove(filepath.Join(dir, "ledgers-after.json")); err != nil {
		t.Fatal(err)
	}
	if obs, err = X03(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() of a voip-controller never Ready again, without ledgers-after.json = %s, %v, want FAIL", verdict(obs), err)
	}
}

// noTerms has no ControlTerm, so Lead returns right after it starts to lead.
type noTerms struct{}

var errNoTerm = errors.New("no ControlTerm")

func (noTerms) Get(context.Context, string) (*v1alpha1.ControlTerm, error) { return nil, errNoTerm }

func (noTerms) Update(context.Context, *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	return nil, errNoTerm
}

// The Lease and the log line that x03-controller-works wants are those of
// voip-controller's own leader election.
func TestControllerWorksAfterLead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		identity string
		want     runjson.JudgmentResult
	}{
		{identity: "vc-c", want: "holds"},
		{identity: "vc-b", want: "fail"},
	}
	for _, tt := range tests {
		kc := fake.NewClientset()
		var log strings.Builder
		cfg := controller.LeadConfig{Leases: kc.CoordinationV1(), Namespace: "dra-voip-system", Identity: tt.identity,
			Terms: noTerms{}, Term: "kamailio", Log: slog.New(slog.NewTextHandler(&log, nil)), Health: controller.NewHealth()}
		if err := controller.Lead(t.Context(), cfg, nil); !errors.Is(err, errNoTerm) {
			t.Fatalf("Lead() as %s = %v, want %v", tt.identity, err, errNoTerm)
		}
		leases, err := kc.CoordinationV1().Leases("dra-voip-system").List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		r := restart()
		r.After.Leases, r.Log = leases.Items, log.String()
		if got := ControllerWorks(r); got.Result != tt.want {
			t.Errorf("ControllerWorks() after Lead as %s = %s %q, want %s", tt.identity, got.Result, got.Reasons, tt.want)
		}
	}
}
