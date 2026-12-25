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
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/thc1006/dra-voip/internal/events"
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
		want   string // holds, or the class of the first reason
	}{
		{"one at a time", func(*Publishers) {}, "holds"},
		{"two Ready", func(p *Publishers) { p.Polls[1] = []string{"old", "new"} }, "acceptance-limit"},
		{"first publication untainted", func(p *Publishers) { p.Slices = append(p.Slices, tainted("12", "")) }, "acceptance-limit"},
		{"not yet tainted before", func(p *Publishers) {
			p.Before = []resourceapi.ResourceSlice{owned(tainted("9", ""), "1")}
			p.Slices = append([]resourceapi.ResourceSlice{tainted("9", "")}, p.Slices...)
		}, "precondition"},
		{"only an unrelated taint before", func(p *Publishers) { p.Before[0].Spec.Devices[0].Taints[0].Key = "example.com/x" }, "precondition"},
		{"no slice seen", func(p *Publishers) { p.Slices = nil }, "observation-requirement"},
		{"not yet tainted before, nor in the watch's first slice", func(p *Publishers) {
			p.Before, p.Slices = nil, append([]resourceapi.ResourceSlice{tainted("9", "")}, p.Slices...)
		}, "precondition"},
		{"relay not kept", func(p *Publishers) { p.Kept = false }, "acceptance-limit"},
		{"published again", func(p *Publishers) { p.After[0].Spec.Devices[0].Taints[0].TimeAdded = &metav1.Time{} }, "holds"},
		{"taint gone after", func(p *Publishers) {
			p.Same, p.After = true, []resourceapi.ResourceSlice{owned(tainted("12", ""), "2")}
		}, "acceptance-limit"},
		{"owner changed", func(p *Publishers) { p.Same, p.After[0].OwnerReferences[0].UID = true, "n2" }, "acceptance-limit"},
		{"no relay, slices kept", func(p *Publishers) { p.Same, p.Block, p.Kept = true, "", false }, "holds"},
		{"slices not read", func(p *Publishers) { p.Same, p.Block, p.Before = true, "", nil }, "observation-requirement"},
		{"not upgraded", func(p *Publishers) { p.Setup = "no new Pod was Ready" }, "precondition"},
		{"not upgraded, two at once", func(p *Publishers) {
			p.Setup, p.Polls[1] = "no new Pod was Ready", []string{"old", "new"}
		}, "acceptance-limit"},
		{"not upgraded, untainted", func(p *Publishers) {
			p.Setup, p.Slices = "no new Pod was Ready", append(p.Slices, tainted("12", ""))
		}, "acceptance-limit"},
		{"not yet tainted before, two at once", func(p *Publishers) {
			p.Before, p.Polls[1] = nil, []string{"old", "new"}
		}, "acceptance-limit"},
		{"not yet tainted before, relay not kept", func(p *Publishers) { p.Before, p.Kept = nil, false }, "acceptance-limit"},
		{"watch broke", func(p *Publishers) { p.Whole = false }, "observation-requirement"},
		{"no polls", func(p *Publishers) { p.Polls = nil }, "observation-requirement"},
		{"no Pod at any poll", func(p *Publishers) { p.Polls = [][]string{{}, {}} }, "observation-requirement"},
	} {
		p := upgraded()
		c.change(&p)
		if got := OnePublisher(p); class(got) != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

// class is o's result when it holds, else the class of its first reason.
func class(o Observation) string {
	if len(o.Reasons) == 0 {
		return string(o.Result)
	}
	c, _, _ := strings.Cut(string(o.Reasons[0]), "/")
	return c
}

func TestOnePublisherFirstPublication(t *testing.T) {
	const (
		taint   = `{"devices":{"` + blockA + `":"dra.voip/state=Starting:NoSchedule"}}`
		none    = `{"devices":{"` + blockA + `":""}}`
		other   = `{"devices":{"` + blockA + `":"example.com/x=y:NoSchedule"}}`
		another = `{"devices":{"ep-other":""}}`
	)
	// in gives the events of record to process.
	in := func(process string, record []events.Event) []events.Event {
		for i := range record {
			record[i].Process = process
		}
		return record
	}
	old := corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "old"}}
	old.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.Now()}}}}
	created := corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "new"}}
	for _, c := range []struct {
		name    string
		records map[string][]events.Event
		want    string
	}{
		{"first with its taint", map[string][]events.Event{"new": in("p", record("register", `{}`, "publish-resources", taint, "publish-resources", none))}, "holds"},
		{"first without a taint", map[string][]events.Event{"new": in("p", record("publish-resources", another, "publish-resources", none, "publish-resources", taint))}, "acceptance-limit"},
		{"first with another taint only", map[string][]events.Event{"new": in("p", record("publish-resources", other))}, "acceptance-limit"},
		{"first after a restart without a taint", map[string][]events.Event{"new": append(in("p1", record("publish-resources", taint)), in("p2", record("publish-resources", none))...)}, "acceptance-limit"},
		{"event lost before the first", map[string][]events.Event{"new": in("p", record("register", `{}`, "publish-resources", taint)[1:])}, "observation-requirement"},
		{"logs not read", nil, "observation-requirement"},
		{"no publication in the logs", map[string][]events.Event{"new": in("p", record("register", `{}`))}, "observation-requirement"},
		{"only the old Pod's", map[string][]events.Event{"old": in("p", record("publish-resources", taint))}, "observation-requirement"},
	} {
		p := Publishers{Polls: [][]string{{"old"}, {"new"}}, Whole: true, Block: blockA, Kept: true,
			Slices:  []resourceapi.ResourceSlice{tainted("10", "Starting")},
			Before:  []resourceapi.ResourceSlice{tainted("10", "Starting")},
			Upgrade: &Upgrade{Ready: true, Pods: []corev1.Pod{old, created}, Whole: true, Old: "old", Records: c.records}}
		if got := OnePublisher(p); class(got) != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
		// A publication without the taint counts also when a log was not read.
		p.Upgrade.Unread = map[string]bool{"new": true}
		want := c.want
		if want == "holds" {
			want = "observation-requirement"
		}
		if got := OnePublisher(p); class(got) != want {
			t.Errorf("%s, a log not read: %s %q, want %s", c.name, got.Result, got.Reasons, want)
		}
	}
}

func TestNodeRecord(t *testing.T) {
	const event = `dravoip-event {"seq":1,"kind":"register","data":{"node":"w"}}` + "\n"
	const unread = "unable to retrieve container logs for containerd://c2179e18"
	for _, c := range []struct {
		name, log string
		events    int
		whole     bool
	}{
		{"whole", "starting\n" + event, 1, true},
		{"cut after an event", event + unread, 1, false},
		{"only kubelet's error", unread, 0, false},
		{"kubelet's error with a newline", unread + "\n", 0, false},
		{"empty", "", 0, false},
	} {
		if got, whole := nodeRecord([]byte(c.log)); len(got) != c.events || whole != c.whole {
			t.Errorf("%s: %d events, whole %t, want %d, %t", c.name, len(got), whole, c.events, c.whole)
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
	killed := pod("old", true) // kubelet starts its container again
	killed.Status.ContainerStatuses[0].State.Terminated.FinishedAt = metav1.NewTime(end.Add(-time.Minute))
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
		{"the old one ran again, registered before its last end", []corev1.Pod{running, killed, running, created, ended}, at(-5000), true, "fail"},
		{"the old one ran again, its last end not seen", []corev1.Pod{running, killed, running, created}, at(1800), true, "void"},
		{"registered before an end, then the old one ran again", []corev1.Pod{running, created, killed, running}, at(-61000), true, "fail"},
		{"seen after an end, the old one ran again, registered before that end", []corev1.Pod{running, killed, created, running}, at(-61000), true, "fail"},
		{"registered before the end, watch broke", []corev1.Pod{running, created, ended}, at(-500), false, "fail"},
		{"beside it, refused", []corev1.Pod{running, created, ended}, map[string][]time.Time{"new": nil}, true, "holds"},
		{"registered in that second", []corev1.Pod{running, created, ended}, at(400), true, "void"},
		{"beside it, logs not read", []corev1.Pod{running, created, ended}, nil, true, "void"},
		{"end not seen", []corev1.Pod{running, created}, at(1800), true, "void"},
		{"watch broke", []corev1.Pod{running, ended, created}, nil, false, "void"},
	} {
		p := Publishers{Polls: [][]string{{"old"}, {"new"}}, Whole: true,
			Upgrade: &Upgrade{Ready: true, Pods: c.pods, Whole: c.whole, Old: "old", Registers: c.registers}}
		if got := OnePublisher(p); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
		if len(c.registers["new"]) == 0 {
			continue
		}
		// A register event counts also when a later log was not read.
		p.Upgrade.Unread = map[string]bool{"new": true}
		if got := OnePublisher(p); (got.Result == "fail") != (c.want == "fail") || got.Result == "holds" {
			t.Errorf("%s, a log not read: %s %q", c.name, got.Result, got.Reasons)
		}
	}
}

func TestOnePublisherReady(t *testing.T) {
	end := time.Date(2026, 12, 10, 4, 8, 10, 0, time.UTC)
	pod := func(uid string, state corev1.ContainerState) corev1.Pod {
		p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: types.UID(uid)}}
		p.Status.Phase = corev1.PodRunning
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: state}}
		return p
	}
	ran := func(d time.Duration) corev1.ContainerState {
		return corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(end.Add(-d))}}
	}
	old := pod("old", corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(end.Add(-170 * time.Second))}})
	waiting := pod("new", corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}})
	notRun := pod("new", corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "StartError", StartedAt: metav1.Unix(0, 0)}})
	wasReady := pod("new", ran(150*time.Second))
	wasReady.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	for _, c := range []struct {
		name  string
		pods  []corev1.Pod
		ready bool
		want  string
	}{
		{"Ready", []corev1.Pod{old, waiting, wasReady}, true, "holds"},
		{"ran and never Ready", []corev1.Pod{old, waiting, pod("new", ran(150*time.Second))}, false, "acceptance-limit"},
		{"crashed again and again", []corev1.Pod{old, pod("new", ran(150*time.Second)), pod("new", ran(9*time.Second)), waiting}, false, "acceptance-limit"},
		{"never started", []corev1.Pod{old, waiting}, false, "precondition"},
		{"the runtime could not start it", []corev1.Pod{old, waiting, notRun}, false, "precondition"},
		{"started late", []corev1.Pod{old, waiting, pod("new", ran(9*time.Second))}, false, "precondition"},
		{"no new Pod", []corev1.Pod{pod("old", ran(300*time.Second)), old}, false, "precondition"},
		{"Ready, but the old Pod stayed", []corev1.Pod{pod("old", ran(300*time.Second)), wasReady}, false, "precondition"},
		{"Ready, but the old Pod ended and stayed", []corev1.Pod{old, waiting, wasReady}, false, "precondition"},
		{"Ready, then crashed for good", []corev1.Pod{old, wasReady, waiting}, false, "acceptance-limit"},
	} {
		p := Publishers{Polls: [][]string{{"old"}, {"new"}}, Whole: true,
			Upgrade: &Upgrade{Pods: c.pods, Whole: true, Old: "old", Ready: c.ready, End: end}}
		if got := OnePublisher(p); class(got) != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
		p.Polls[0] = []string{"old", "new"}
		if got := OnePublisher(p); got.Result != "fail" {
			t.Errorf("%s, two at once: %s %q, want fail", c.name, got.Result, got.Reasons)
		}
	}
}

func TestSecondRefused(t *testing.T) {
	const held = "dra-voip-node: another dra-voip-node holds @dra-voip-node in this network namespace, pid 812: address already in use\n"
	const port = "dra-voip-node: port 9440 for /readyz is held by 127.0.0.1:9440 of uid 0 (socket inode 906686382)\n"
	const registered = `dravoip-event {"seq":2,"kind":"register","data":{"node":"w"}}` + "\n"
	const cut = `dravoip-event {"seq":3,"ki` + "\n"
	// ended is a Pod whose containers c0, c1 and so on ended with logs.
	ended := func(logs ...string) Second {
		s := Second{Scheduled: true, Exits: len(logs), Logs: map[string]string{}}
		for i, log := range logs {
			id := fmt.Sprintf("c%d", i)
			s.Ended, s.Logs[id] = append(s.Ended, id), log
		}
		return s
	}
	// second is a Pod whose first container was refused and whose second one,
	// with log, still runs.
	second := func(log string, ranOn bool) Second {
		s := ended(held)
		s.Running, s.RanOn, s.Logs["c1"] = "c1", ranOn, log
		return s
	}
	for _, c := range []struct {
		name string
		s    Second
		want runjson.JudgmentResult
	}{
		{"socket held, ended twice", ended(held, held), "holds"},
		{"port held, ended twice", ended(port, port), "void"},
		{"ended once", ended(held), "void"},
		{"an end not seen", Second{Scheduled: true, Exits: 2, Ended: []string{"c0"}, Logs: map[string]string{"c0": held}}, "void"},
		{"a log not read", Second{Scheduled: true, Exits: 2, Ended: []string{"c0", "c1"}, Logs: map[string]string{"c1": held}}, "void"},
		{"a log of another container", Second{Scheduled: true, Exits: 2, Ended: []string{"c0", "c1"}, Logs: map[string]string{"c0": held, "c2": held}}, "void"},
		{"an empty log", ended(held, ""), "void"},
		{"ended without the reason", ended(held, "panic\n"), "fail"},
		{"a log cut before the reason", ended(held, "starting\nunable to retrieve container logs"), "void"},
		{"a log that kubelet read in part", ended(held, held+"unable to retrieve container logs"), "void"},
		{"never started, or only just", Second{Scheduled: true}, "void"},
		{"the first ran on", Second{Scheduled: true, Running: "c0", RanOn: true}, "fail"},
		{"the second ran on", second("", true), "fail"},
		{"the second only just started", second("", false), "void"},
		{"the second only just started, with other text", second("starting\n", false), "void"},
		{"the second only just started, and registered", second(registered, false), "fail"},
		{"a cut event line", ended(held, cut+held), "void"},
		{"registered, then a cut event line", ended(held, registered+cut+held), "fail"},
		{"registered", ended(held, registered+held), "fail"},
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
	const driver = "writes no ResourceSlice of another driver"
	for _, c := range []struct {
		name   string
		writes []Write
		want   runjson.JudgmentResult
	}{
		{"all denied", []Write{{denied, ""}, {denied, "of its own node only"}, {denied, ""}}, "holds"},
		{"update went through", []Write{{denied, ""}, {"", ""}, {denied, ""}}, "fail"},
		{"denied by another rule", []Write{{denied, driver}, {denied, ""}, {denied, ""}}, "fail"},
		{"one tried, which went through", []Write{{"", ""}}, "fail"},
		{"RBAC refused", []Write{{rbac, ""}, {denied, ""}, {denied, ""}}, "void"},
		{"two tried", []Write{{denied, ""}, {denied, ""}}, "void"},
		{"none tried", nil, "void"},
	} {
		if got := WritesRefused(c.writes); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

func TestReadyzSource(t *testing.T) {
	src, err := os.ReadFile("../../../pkg/endpoint/collision.go")
	if err != nil {
		t.Fatal(err)
	}
	got, err := readyzSource(src, 9441)
	want := bytes.Replace(src, []byte("const NodeReadyzPort = 9440\n"), []byte("const NodeReadyzPort = 9441\n"), 1)
	if err != nil || !bytes.Equal(got, want) || bytes.Equal(got, src) {
		t.Errorf("readyzSource: %v, or not collision.go with port 9441", err)
	}
	if _, err := readyzSource([]byte("package endpoint\n"), 9441); err == nil {
		t.Error("readyzSource of a file without NodeReadyzPort: no error")
	}
}

func TestSecondDaemonSet(t *testing.T) {
	hostPath := func(name, path string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: path}}}
	}
	labels := map[string]string{"app.kubernetes.io/name": "dra-voip-node"}
	first := appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "dra-voip-node", Namespace: "dra-voip-system"}, Spec: appsv1.DaemonSetSpec{
		Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels},
			Spec: corev1.PodSpec{HostNetwork: true, ServiceAccountName: "dra-voip-node",
				Containers: []corev1.Container{{Name: "node", Image: "node@sha256:1", ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{Host: "127.0.0.1", Port: intstr.FromInt32(9440), Path: "/readyz"}}},
					Args:  []string{"--witness-source=none", "--metrics-address=$(HOST_IP):29400"},
					Ports: []corev1.ContainerPort{{Name: "metrics", ContainerPort: 29400}}}},
				Volumes: []corev1.Volume{hostPath("state", "/var/lib/dra-voip"), hostPath("run", "/run/dra-voip"), hostPath("plugin", "/var/lib/kubelet/plugins/dra.voip")}}}}}
	for _, otherPath := range []bool{false, true} {
		kept := *first.DeepCopy()
		got := secondDaemonSet(first, worker1, "node@sha256:2", otherPath)
		if !reflect.DeepEqual(first, kept) {
			t.Fatalf("otherPath %t: the first DaemonSet changed", otherPath)
		}
		// Undo the changes the copy is to have; the rest must be the first's.
		spec := got.Spec.Template.Spec
		c := spec.Containers[0]
		if got.Name == first.Name || c.Image != "node@sha256:2" || c.ReadinessProbe.HTTPGet.Port != intstr.FromInt32(9441) ||
			!reflect.DeepEqual(spec.NodeSelector, map[string]string{corev1.LabelHostname: worker1}) {
			t.Errorf("otherPath %t: name %s, image %s, probe port %v, node selector %v", otherPath, got.Name, c.Image, c.ReadinessProbe.HTTPGet.Port, spec.NodeSelector)
		}
		if !slices.Equal(c.Args, []string{"--witness-source=none"}) || c.Ports != nil {
			t.Errorf("otherPath %t: args %q, ports %+v, want the first's without the metrics listener", otherPath, c.Args, c.Ports)
		}
		moved := 0
		for i, v := range spec.Volumes {
			if v.HostPath.Path != first.Spec.Template.Spec.Volumes[i].HostPath.Path {
				moved++
				spec.Volumes[i] = first.Spec.Template.Spec.Volumes[i]
			}
		}
		if want := map[bool]int{false: 0, true: 2}[otherPath]; moved != want {
			t.Errorf("otherPath %t: %d hostPaths moved, want %d", otherPath, moved, want)
		}
		c.Image, c.ReadinessProbe.HTTPGet.Port = first.Spec.Template.Spec.Containers[0].Image, intstr.FromInt32(9440)
		c.Args, c.Ports = first.Spec.Template.Spec.Containers[0].Args, first.Spec.Template.Spec.Containers[0].Ports
		spec.Containers, spec.NodeSelector = []corev1.Container{c}, nil
		if !reflect.DeepEqual(spec, first.Spec.Template.Spec) {
			t.Errorf("otherPath %t: the copy's Pod spec differs in more than node, image, probe port, metrics listener and hostPaths:\n%+v\n%+v", otherPath, spec, first.Spec.Template.Spec)
		}
	}
}
