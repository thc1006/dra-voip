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
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// gateSet is a socket-set event of a0 with the gateIngress socket of
// each of the PID namespaces.
func gateSet(namespaces ...int) string {
	var sockets []map[string]any
	for i, ns := range namespaces {
		sockets = append(sockets, map[string]any{"proto": 1, "local": "10.89.3.2:25001", "inode": 7 + i, "pidNSs": []int{ns}})
	}
	b, _ := json.Marshal(map[string]any{"block": "a0", "sockets": sockets})
	return string(b)
}

// bindError is how voip-relay ends when another process holds the gate.
const bindError = "gateIngress: listen udp4 10.89.3.2:25001: bind: address already in use"

// twice returns a two-containers control in which the second process
// ended when it could not bind gateIngress.
func twice() Twice {
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "twice"}}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://1", Ready: true},
		{Name: "again", ContainerID: "containerd://2", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: bindError}}}}
	cl := running("twice", "worker", "a0").Claim
	cl.UID = "c4"
	r := record("register", `{}`, "prepare-result", `{"claim":"c4","cdiID":"dra.voip/endpoint=claim-c4"}`,
		"socket-set", gateSet(9), "authorize-result", `{"claim":"c4","result":"OK","epoch":"e1"}`)
	return Twice{Unbound: true, Pod: p, Claim: cl, Gate: files.EndpointListener{BindIP: "10.89.3.2", Port: 25001, Transport: "UDP"},
		Epochs: []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c4", Epoch: "e1"}}}, Record: r, Mark: r[0]}
}

// add appends events of kind and data to w's record.
func (w *Twice) add(kindData ...string) {
	for i := 0; i < len(kindData); i += 2 {
		w.Record = append(w.Record, events.Event{Seq: uint64(len(w.Record) + 1), Kind: kindData[i], Data: json.RawMessage(kindData[i+1])})
	}
}

// loseFirst drops the first event of w's record, its mark.
func (w *Twice) loseFirst() {
	for i := range w.Record {
		w.Record[i].Realtime = int64(i + 1)
	}
	w.Mark, w.Record = w.Record[0], w.Record[1:]
}

// runBoth has both of w's containers Ready and still running after first
// and second.
func (w *Twice) runBoth(first, second time.Duration) {
	w.At = time.Unix(1000, 0)
	for i, ran := range []time.Duration{first, second} {
		s := &w.Pod.Status.ContainerStatuses[i]
		s.Ready, s.State = true, corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(w.At.Add(-ran))}}
	}
}

func TestTwoContainers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Twice)
		want   runjson.JudgmentResult
	}{
		{"second ended before AuthorizeStart", func(*Twice) {}, "holds"},
		{"second refused", func(w *Twice) {
			w.Pod.Status.ContainerStatuses[1].State = corev1.ContainerState{}
			w.add("authorize-result", `{"claim":"c4","result":"AlreadyAuthorized"}`)
		}, "holds"},
		{"first ended, second running", func(w *Twice) {
			st := w.Pod.Status.ContainerStatuses
			st[0], st[1].State = corev1.ContainerStatus{Name: "relay", ContainerID: "containerd://1", State: st[1].State}, corev1.ContainerState{}
		}, "void"},
		{"binding still there", func(w *Twice) { w.Unbound = false }, "void"},
		{"second never started", func(w *Twice) { w.Pod.Status.ContainerStatuses[1].ContainerID = "" }, "void"},
		{"no sign of the second", func(w *Twice) { w.Pod.Status.ContainerStatuses[1].State = corev1.ContainerState{} }, "void"},
		{"both run past the budget", func(w *Twice) { w.runBoth(131*time.Second, 131*time.Second) }, "fail"},
		{"both run past the budget, record with a gap", func(w *Twice) {
			w.runBoth(170*time.Second, 131*time.Second)
			w.Record = w.Record[1:]
		}, "fail"},
		{"the second started late", func(w *Twice) { w.runBoth(170*time.Second, 5*time.Second) }, "void"},
		{"the second within the budget", func(w *Twice) { w.runBoth(170*time.Second, 130*time.Second) }, "void"},
		{"both run, the time not read", func(w *Twice) {
			w.runBoth(170*time.Second, 170*time.Second)
			w.At = time.Time{}
		}, "void"},
		{"both run past the budget, the second refused", func(w *Twice) {
			w.runBoth(170*time.Second, 170*time.Second)
			w.add("authorize-result", `{"claim":"c4","result":"AlreadyAuthorized"}`)
		}, "fail"},
		{"both run within the budget, the second refused", func(w *Twice) {
			w.runBoth(170*time.Second, 130*time.Second)
			w.add("authorize-result", `{"claim":"c4","result":"AlreadyAuthorized"}`)
		}, "holds"},
		{"only the first retried", func(w *Twice) {
			w.Pod.Status.ContainerStatuses[1].State = corev1.ContainerState{}
			w.add("authorize-result", `{"claim":"c4","result":"Unavailable"}`)
		}, "void"},
		{"record with a gap", func(w *Twice) { w.Record = w.Record[1:] }, "void"},
		{"record with a gap, two epochs", func(w *Twice) {
			w.add("authorize-result", `{"claim":"c4","result":"OK","epoch":"e2"}`)
			w.loseFirst()
		}, "fail"},
		{"record with a gap, foreign socket left alone", func(w *Twice) {
			w.add("socket-set", gateSet(10))
			w.loseFirst()
		}, "fail"},
		{"record with a gap, foreign socket's BlockQuarantine", func(w *Twice) {
			w.add("socket-set", gateSet(10))
			w.loseFirst()
			w.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "a0", Reason: "ForeignSocket"}}}
		}, "void"},
		{"two epochs", func(w *Twice) { w.add("authorize-result", `{"claim":"c4","result":"OK","epoch":"e2"}`) }, "fail"},
		{"two epochs, no sign of the second", func(w *Twice) {
			w.Pod.Status.ContainerStatuses[1].State = corev1.ContainerState{}
			w.add("authorize-result", `{"claim":"c4","result":"OK","epoch":"e2"}`)
		}, "fail"},
		{"two RelayEpochs", func(w *Twice) { w.Epochs = append(w.Epochs, w.Epochs[0]) }, "fail"},
		{"two gateIngress sockets", func(w *Twice) { w.add("socket-set", gateSet(9, 9)) }, "fail"},
		{"foreign socket left alone", func(w *Twice) { w.add("socket-set", gateSet(9), "socket-set", gateSet(10)) }, "fail"},
		{"foreign socket quarantined", func(w *Twice) {
			w.add("socket-set", gateSet(10), "block-state", `{"block":"a0","from":"Starting","to":"Quarantined"}`)
			w.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "a0", Reason: "ForeignSocket"}}}
		}, "holds"},
	} {
		w := twice()
		tc.change(&w)
		o := TwoContainers(w)
		if o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
		if slices.Contains(o.Reasons, "content/k04-two-containers: ") {
			t.Errorf("%s: an empty reason in %q", tc.name, o.Reasons)
		}
	}
}

func TestTwoContainersSaysHow(t *testing.T) {
	refused := twice()
	refused.Pod.Status.ContainerStatuses[1].State = corev1.ContainerState{}
	refused.add("authorize-result", `{"claim":"c4","result":"AlreadyAuthorized"}`)
	for _, tc := range []struct {
		name string
		w    Twice
		want string
	}{
		{"ended", twice(), `content/k04-two-containers: container again ended with exit code 1 and no epoch: "` + bindError + `"`},
		{"refused", refused, "content/k04-two-containers: AuthorizeStart of claim c4 answered AlreadyAuthorized"},
	} {
		if o := TwoContainers(tc.w); !slices.Contains(o.Reasons, runjson.Reason(tc.want)) {
			t.Errorf("%s: got %s %q, want the reason %q", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
