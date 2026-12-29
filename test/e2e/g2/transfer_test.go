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

package g2

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// transferRun is a run of the transfer case: relay-1 had block a0 of node
// w0, whose record went to w1 at 100 s, and path is relay-2's part.
type transferRun struct {
	path      run
	before    v1alpha1.EndpointOwnership
	old, left v1alpha1.RelayEpoch
	sets      []setSeen
	events    []corev1.Event
}

func setAt(at float64, id int32, claim, epoch string) setSeen {
	s := setSeen{At: at}
	s.Event.Object.Spec = v1alpha1.SetAuthoritySpec{SetID: id, ClaimUID: claim, Epoch: epoch, Candidate: claim != ""}
	return s
}

func passingTransfer() transferRun {
	r := transferRun{path: passing()}
	r.old.Name, r.old.UID = "re-0", "uid-0"
	r.old.Spec = v1alpha1.RelayEpochSpec{Node: "w0", Block: "a0", ClaimUID: "c0", Epoch: "e0", SetID: 4000, Incarnation: 1}
	r.old.Status.Node.Phase = "Registrable"
	r.left = r.old
	re, eo := &r.path.re, &r.path.eos.Items[0]
	re.Spec.ClaimUID, re.Spec.SetID, re.Spec.Incarnation = "c1", 5000, 2
	r.before.Name = eo.Name
	r.before.Spec.Blocks = []v1alpha1.BlockEntry{{Name: "a0"}}
	eo.Spec.Owners = []v1alpha1.Owner{{NodeName: "w0", Incarnation: 1}, {NodeName: "w1", Incarnation: 2}}
	eo.Status.WriterIncarnation = 2
	r.sets = []setSeen{setAt(50, 4000, "c0", "e0"), setAt(101, 4000, "", ""), setAt(150, 5000, "", ""), setAt(160, 5000, "c1", "e1"), setAt(190, 5000, "", "")}
	r.events = []corev1.Event{{Reason: "NotBlockOwner", InvolvedObject: corev1.ObjectReference{UID: "uid-0"}, FirstTimestamp: metav1.Unix(100, 0)},
		{Reason: "NotBlockOwner", InvolvedObject: corev1.ObjectReference{UID: "uid-9"}}, {Reason: "Drained", InvolvedObject: corev1.ObjectReference{UID: "uid-0"}}}
	return r
}

func (r transferRun) write(t *testing.T) string {
	t.Helper()
	dir := r.path.write(t)
	file := func(name string, vs ...any) {
		t.Helper()
		var b []byte
		for _, v := range vs {
			l, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			b = append(append(b, l...), '\n')
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file("record-before.json", r.before)
	file("relayepoch-old.json", r.old)
	file("relayepoch-old-after.json", r.left)
	file("events.json", corev1.EventList{Items: r.events})
	file("transfer-time.txt", 100.0)
	var sets []any
	for _, s := range r.sets {
		sets = append(sets, s)
	}
	file("sets-watch.jsonl", sets...)
	return dir
}

func TestTransfer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		edit func(r *transferRun)
		want string
	}{
		{"passes", func(*transferRun) {}, ""},
		{"the old set kept its candidate", func(r *transferRun) { r.sets = append(r.sets[:1], r.sets[2:]...) }, "set 4000 is still a candidate"},
		{"the old set got a candidate again", func(r *transferRun) { r.sets = append(r.sets, setAt(170, 4000, "c0", "e0")) }, "set 4000 is a candidate under Claim c0 70.0 s"},
		{"the new set took the old relay", func(r *transferRun) { r.sets = append(r.sets, setAt(170, 5000, "c0", "e0")) }, "not relay-2's"},
		{"relay-2 never a candidate", func(r *transferRun) { r.sets = r.sets[:3] }, "set 5000 of relay-2 never was a candidate"},
		{"relay-1 not seen as a candidate", func(r *transferRun) { r.sets = r.sets[1:] }, "setup: the watch has no candidate set 4000"},
		{"relay-1's epoch ended", func(r *transferRun) { r.left.Status.Node.Phase = "Ended" }, "want uid-0 still Registrable"},
		{"no Event", func(r *transferRun) { r.events = r.events[1:] }, "0 Events NotBlockOwner"},
		{"the Event before the transfer", func(r *transferRun) { r.events[0].FirstTimestamp = metav1.Unix(99, 0) }, "came before the transfer"},
		{"the watch cut in the call", func(r *transferRun) { r.sets = r.sets[:4] }, "setup: the watch ends before set 5000"},
		{"the old set a candidate in a cut watch", func(r *transferRun) { r.sets = append(r.sets[:4], setAt(170, 4000, "c0", "e0")) }, "set 4000 is a candidate under Claim c0 70.0 s"},
		{"the Event again", func(r *transferRun) { r.events[0].Count = 2 }, "2 Events NotBlockOwner"},
		{"the new owner did not write", func(r *transferRun) { r.path.eos.Items[0].Status.WriterIncarnation = 1 }, "writer 1"},
		{"the old owner stays", func(r *transferRun) { r.path.eos.Items[0].Spec.Owners = r.path.eos.Items[0].Spec.Owners[:1] }, "has owner w0 at 1"},
		{"relay-2 on an old block", func(r *transferRun) {
			r.before.Spec.Blocks = append(r.before.Spec.Blocks, v1alpha1.BlockEntry{Name: "b0"})
		}, "which the old owner had"},
		{"the call was not heard", func(r *transferRun) { r.path.heard["ua-a"] = "ua-a" }, "ua-a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := passingTransfer()
			c.edit(&r)
			switch err := Transfer(r.write(t)); {
			case c.want == "" && err != nil:
				t.Errorf("Transfer: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("Transfer: %v, want %q", err, c.want)
			}
		})
	}
}

// A file that is missing, empty or cut fails the setup and hides nothing
// that the path's files show.
func TestTransferEvidence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"record-before.json", "endpointownerships.json", "relayepoch-old.json", "relayepoch-old-after.json", "events.json", "transfer-time.txt", "sets-watch.jsonl"} {
		r := passingTransfer()
		r.path.heard["ua-a"] = "ua-a"
		dir := r.write(t)
		file := filepath.Join(dir, name)
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range [][]byte{nil, {}, b[:len(b)-3]} {
			if bad == nil {
				err = os.Remove(file)
			} else {
				err = os.WriteFile(file, bad, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			err = Transfer(dir)
			if err == nil || !strings.Contains(err.Error(), "setup: ") || name != "endpointownerships.json" && !strings.Contains(err.Error(), "ua-a") {
				t.Errorf("%s of %d bytes: %v", name, len(bad), err)
			}
		}
	}
}

func TestTransferRolledBack(t *testing.T) {
	const frozen = "level=WARN msg=\"record frozen by unacked conflicts\"\n"
	event := func(realtime string) string {
		return `dravoip-event {"seq":1,"process":"p","realtime":` + realtime + `,"kind":"external-lock"}` + "\n"
	}
	for _, c := range []struct {
		name string
		edit func(with, after *v1alpha1.EndpointOwnership, pod *corev1.Pod, log *string)
		want string
	}{
		{"passes", func(_, _ *v1alpha1.EndpointOwnership, _ *corev1.Pod, _ *string) {}, ""},
		{"acknowledged", func(w, a *v1alpha1.EndpointOwnership, _ *corev1.Pod, _ *string) {
			w.Spec.ConflictAck, a.Spec.ConflictAck = 1, 1
		}, "1 acknowledged"},
		{"another conflict", func(w, a *v1alpha1.EndpointOwnership, _ *corev1.Pod, _ *string) {
			w.Status.Conflicts[0].Reason, a.Status.Conflicts[0].Reason = "DuplicateIdentity", "DuplicateIdentity"
		}, "want a new ForeignMachine of w0"},
		{"record written", func(_, a *v1alpha1.EndpointOwnership, _ *corev1.Pod, _ *string) { a.Status.Generation++ }, "changed the record"},
		{"restarted", func(_, _ *v1alpha1.EndpointOwnership, p *corev1.Pod, _ *string) {
			p.Status.ContainerStatuses[0].RestartCount = 1
		}, "did not run on"},
		{"not frozen", func(_, _ *v1alpha1.EndpointOwnership, _ *corev1.Pod, l *string) { *l = event("220000000000") }, "did not log"},
		{"stuck at once", func(_, _ *v1alpha1.EndpointOwnership, _ *corev1.Pod, l *string) { *l = frozen }, "wrote no event"},
		{"stuck later", func(_, _ *v1alpha1.EndpointOwnership, _ *corev1.Pod, l *string) { *l = frozen + event("219000000000") }, "wrote no event"},
		{"log cut", func(_, _ *v1alpha1.EndpointOwnership, _ *corev1.Pod, l *string) { *l = (*l)[:len(*l)-4] }, "setup: rolled.log"},
		{"kubelet's error", func(_, _ *v1alpha1.EndpointOwnership, _ *corev1.Pod, l *string) {
			*l += "unable to retrieve container logs for containerd://1\n"
		}, "setup: rolled.log"},
		{"round failed", func(_, _ *v1alpha1.EndpointOwnership, _ *corev1.Pod, l *string) {
			*l += "msg=\"periodic round failed\"\n"
		}, "a round of the old build failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			record := func() *v1alpha1.EndpointOwnership {
				return &v1alpha1.EndpointOwnership{Status: v1alpha1.EndpointOwnershipStatus{Conflicts: []v1alpha1.Conflict{{NodeName: "w0", Reason: "ForeignMachine"}}}}
			}
			with, after := record(), record()
			running := &corev1.ContainerStateRunning{StartedAt: metav1.Unix(200, 0)}
			pod := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Running: running}}}}}
			log := frozen + event("220000000000")
			c.edit(with, after, pod, &log)
			dir := passingTransfer().write(t)
			for name, v := range map[string]any{"record-conflict.json": with, "record-rolled.json": after, "rolled-pod.json": pod} {
				b, err := json.Marshal(v)
				if err == nil {
					err = os.WriteFile(filepath.Join(dir, name), b, 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			for name, s := range map[string]string{"rollback.txt": "base\n", "rolled.log": log} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			switch err := Transfer(dir); {
			case c.want == "" && err != nil:
				t.Errorf("Transfer: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("Transfer: %v, want %q", err, c.want)
			}
			if err := os.Remove(filepath.Join(dir, "rolled.log")); err != nil {
				t.Fatal(err)
			}
			if err := Transfer(dir); err == nil || !strings.Contains(err.Error(), "setup: ") {
				t.Errorf("without the log: %v", err)
			}
		})
	}
}
