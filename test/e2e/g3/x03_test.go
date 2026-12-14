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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func relayPod(ns, name, uid, node string) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("u-" + uid)}, Spec: corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "relay", ContainerID: "c-" + uid}}}}
}

func controllerPod(uid string, restarts int32) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: types.UID("u-" + uid)},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "controller", RestartCount: restarts}}}}
}

func cluster(controller corev1.Pod) Cluster {
	return Cluster{
		Controllers: []corev1.Pod{controller},
		Relays:      []corev1.Pod{relayPod("voip-ns1", "relay-1", "1", "w"), relayPod("voip-ns2", "relay-2", "2", "w2"), relayPod("voip-ns1", "relay-3", "3", "")},
		Ledgers: []corev1.ConfigMap{{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns1"}, Data: map[string]string{"relay-1": "u-1"}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "voip-ns2"}, Data: map[string]string{"relay-2": "u-2"}}},
	}
}

// restart is a sigkill run: voip-controller's container restarted 20 s
// into a call of 60 s, and nothing else changed.
func restart() Restart {
	start := time.Unix(1000, 0)
	r := Restart{Variant: "sigkill", Before: cluster(controllerPod("c", 0)), After: cluster(controllerPod("c", 1)),
		Marks: map[string]time.Time{"restart": start.Add(20 * time.Second), "controller-ready": start.Add(25 * time.Second)}}
	r.Call.Start, r.Call.End = start, start.Add(65*time.Second)
	r.Call.NGRequests = []runjson.NGRequest{{At: start.Add(time.Second), Command: "answer"}, {At: start.Add(60 * time.Second), Command: "delete"}}
	r.Call.Smoke = []runjson.SmokeCheck{{Name: "run", OK: true}}
	return r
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
	tests := []struct {
		name string
		r    Restart
		want runjson.JudgmentResult
	}{
		{name: "sigkill restarts the container", r: restart(), want: "holds"},
		{name: "sigterm makes a new Pod", r: term, want: "holds"},
		{name: "no restart", r: kept, want: "void"},
		{name: "ready after the delete, before run.json's end", r: late, want: "void"},
		{name: "a capture check failed", r: smoke, want: "void"},
		{name: "the callee heard no tone", r: tone, want: "holds"},
		{name: "no smoke check", r: unchecked, want: "void"},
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
	tests := []struct {
		name string
		r    Restart
		want runjson.JudgmentResult
	}{
		{name: "kept", r: restart(), want: "holds"},
		{name: "relay-2 made again", r: recreated, want: "fail"},
		{name: "relay-3 placed", r: placed, want: "fail"},
		{name: "a ledger gone", r: forgot, want: "fail"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RelaysKept(tt.r); got.Result != tt.want {
				t.Errorf("RelaysKept() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}
