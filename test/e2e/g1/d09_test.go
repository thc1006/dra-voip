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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestOnePublisher(t *testing.T) {
	owned := func(s resourceapi.ResourceSlice, uid string) resourceapi.ResourceSlice {
		s.OwnerReferences = []metav1.OwnerReference{{Kind: "Node", Name: worker1, UID: "n1"}}
		s.UID = types.UID("s" + uid)
		return s
	}
	upgraded := func() Publishers {
		return Publishers{Polls: [][]string{{"old"}, {}, {"new"}}, Whole: true, Block: blockA, Kept: true,
			Slices: []resourceapi.ResourceSlice{tainted("10", "Starting"), tainted("11", "Starting")},
			Before: []resourceapi.ResourceSlice{owned(tainted("10", "Starting"), "1")},
			After:  []resourceapi.ResourceSlice{owned(tainted("11", "Starting"), "2")}}
	}
	for _, c := range []struct {
		name   string
		change func(p *Publishers)
		want   runjson.JudgmentResult
	}{
		{"one at a time", func(*Publishers) {}, "holds"},
		{"two Ready", func(p *Publishers) { p.Polls[1] = []string{"old", "new"} }, "fail"},
		{"first publication untainted", func(p *Publishers) { p.Slices = append(p.Slices, tainted("12", "")) }, "fail"},
		{"relay not kept", func(p *Publishers) { p.Kept = false }, "fail"},
		{"published again", func(p *Publishers) { p.After[0].Spec.Devices[0].Taints[0].TimeAdded = &metav1.Time{} }, "holds"},
		{"taint gone after", func(p *Publishers) {
			p.Same, p.After = true, []resourceapi.ResourceSlice{owned(tainted("12", ""), "2")}
		}, "fail"},
		{"owner changed", func(p *Publishers) { p.Same, p.After[0].OwnerReferences[0].UID = true, "n2" }, "fail"},
		{"no relay, slices kept", func(p *Publishers) { p.Same, p.Block, p.Kept = true, "", false }, "holds"},
		{"slices not read", func(p *Publishers) { p.Same, p.Before = true, nil }, "void"},
		{"not upgraded", func(p *Publishers) { p.Setup, p.Polls[1] = "dra-voip-node kept its Pod", []string{"old", "new"} }, "void"},
		{"watch broke", func(p *Publishers) { p.Whole = false }, "void"},
		{"no polls", func(p *Publishers) { p.Polls = nil }, "void"},
	} {
		p := upgraded()
		c.change(&p)
		if got := OnePublisher(p); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

func TestOnePublisherUpgrade(t *testing.T) {
	end := time.Date(2026, 12, 10, 4, 8, 10, 0, time.UTC)
	pod := func(uid string, finished bool) corev1.Pod {
		p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: types.UID(uid)}}
		s := corev1.ContainerStatus{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
		if finished {
			s.State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(end)}}
		}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{s}
		return p
	}
	at := func(ms int) map[string][]time.Time {
		return map[string][]time.Time{"new": {end.Add(time.Duration(ms) * time.Millisecond)}}
	}
	running, ended, created := pod("old", false), pod("old", true), pod("new", false)
	for _, c := range []struct {
		name      string
		pods      []corev1.Pod
		registers map[string][]time.Time
		whole     bool
		want      runjson.JudgmentResult
	}{
		{"created after the old one ended", []corev1.Pod{running, ended, created}, nil, true, "holds"},
		{"beside it, registered after", []corev1.Pod{running, created, ended}, at(1800), true, "holds"},
		{"beside it, registered before it finished", []corev1.Pod{running, created, ended}, at(-500), true, "fail"},
		{"beside it, refused", []corev1.Pod{running, created, ended}, map[string][]time.Time{"new": nil}, true, "holds"},
		{"registered in that second", []corev1.Pod{running, created, ended}, at(400), true, "void"},
		{"beside it, logs not read", []corev1.Pod{running, created, ended}, nil, true, "void"},
		{"end not seen", []corev1.Pod{running, created}, at(1800), true, "void"},
		{"watch broke", []corev1.Pod{running, ended, created}, nil, false, "void"},
	} {
		p := Publishers{Polls: [][]string{{"old"}, {"new"}}, Whole: true,
			Upgrade: &Upgrade{Pods: c.pods, Whole: c.whole, Old: "old", Registers: c.registers}}
		if got := OnePublisher(p); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

func TestSecondRefused(t *testing.T) {
	const held = "dra-voip-node: another dra-voip-node holds @dra-voip-node in this network namespace, pid 812: address already in use"
	const port = "dra-voip-node: port 9440 for /readyz is held by 127.0.0.1:9440 of uid 0 (socket inode 906686382)"
	const registered = `dravoip-event {"seq":2,"kind":"register","data":{"node":"w"}}` + "\n"
	for _, c := range []struct {
		name string
		s    Second
		want runjson.JudgmentResult
	}{
		{"socket held, ended", Second{Scheduled: true, Exits: 2, Log: held}, "holds"},
		{"port held, ended", Second{Scheduled: true, Exits: 1, Log: port}, "void"},
		{"log lost, message kept", Second{Scheduled: true, Exits: 1, Message: held}, "holds"},
		{"nothing read", Second{Scheduled: true, Exits: 1}, "void"},
		{"ended without the reason", Second{Scheduled: true, Exits: 2, Log: "panic"}, "fail"},
		{"stuck", Second{Scheduled: true, Log: held}, "fail"},
		{"registered", Second{Scheduled: true, Exits: 1, Log: registered + held}, "fail"},
		{"elsewhere", Second{}, "void"},
	} {
		if got := SecondRefused(c.s); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

func TestWritesRefused(t *testing.T) {
	const denied = `resourceslices.resource.k8s.io "x" is forbidden: ValidatingAdmissionPolicy 'resourceslices.dra.voip' with binding ` +
		`'resourceslices.dra.voip' denied request: dra-voip-node writes the dra.voip ResourceSlices of its own node only`
	const rbac = `resourceslices.resource.k8s.io is forbidden: User "system:serviceaccount:dra-voip-system:e2e-other" cannot create resource`
	for _, c := range []struct {
		name string
		errs []string
		want runjson.JudgmentResult
	}{
		{"both denied", []string{denied, denied}, "holds"},
		{"update went through", []string{denied, ""}, "fail"},
		{"RBAC refused", []string{rbac, denied}, "void"},
		{"none tried", nil, "void"},
	} {
		if got := WritesRefused(c.errs); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}
