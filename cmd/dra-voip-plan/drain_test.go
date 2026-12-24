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

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

type fakeDrains map[string]*v1alpha1.RelayDrain

func (f fakeDrains) Create(_ context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	if f[rd.Name] != nil {
		return nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: "dra.voip", Resource: "relaydrains"}, rd.Name)
	}
	f[rd.Name] = rd
	return rd, nil
}

func (f fakeDrains) Get(_ context.Context, name string) (*v1alpha1.RelayDrain, error) {
	if f[name] == nil {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relaydrains"}, name)
	}
	return f[name].DeepCopy(), nil
}

// Update fails with a conflict while conflicts is above 0, as after
// voip-controller wrote the status.
func (f fakeDrains) Update(_ context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	if conflicts > 0 {
		conflicts--
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "dra.voip", Resource: "relaydrains"}, rd.Name, errors.New("changed"))
	}
	f[rd.Name] = rd
	return rd, nil
}

var conflicts int

// useDrains has the drain subcommands reach f, with relay-a/relay-1 of UID
// uid-1 and the user admin-1.
func useDrains(t *testing.T, f fakeDrains) {
	t.Helper()
	kc := fake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-0", Namespace: "relay-a", UID: "uid-0"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "relay-a", UID: "uid-1"}})
	kc.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectReview{Status: authv1.SelfSubjectReviewStatus{UserInfo: authv1.UserInfo{Username: "admin-1"}}}, nil
	})
	old := newDrains
	t.Cleanup(func() { newDrains = old })
	newDrains = func(string) (kubernetes.Interface, drains, error) { return kc, f, nil }
}

func TestMainDrain(t *testing.T) {
	f := fakeDrains{}
	useDrains(t, f)
	relay := v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "relay-a", Name: "relay-1", UID: "uid-1"}}
	node := v1alpha1.DrainTarget{Node: "worker-a"}
	for _, c := range []struct {
		name   string
		args   []string
		target v1alpha1.DrainTarget
		want   string
	}{
		{"relay", []string{"-relay", "relay-a/relay-1"}, relay, "asks to drain relay relay-a/relay-1 of UID uid-1\n"},
		{"node", []string{"-node", "worker-a"}, node, "asks to drain the relays on node worker-a\n"},
	} {
		var stdout, stderr bytes.Buffer
		name := v1alpha1.RelayDrainName(c.target)
		if rc := Main(append([]string{"drain"}, c.args...), &stdout, &stderr); rc != 0 || stdout.String() != "RelayDrain "+name+" "+c.want {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 0 and %q", c.name, rc, &stdout, &stderr, c.want)
		}
		if rd := f[name]; rd == nil || rd.Spec != (v1alpha1.RelayDrainSpec{Target: c.target, Requester: "admin-1"}) {
			t.Errorf("%s: request %+v", c.name, rd)
		}
	}
	// Run again, it prints the conditions.
	name := v1alpha1.RelayDrainName(node)
	f[name].Status.Conditions = []metav1.Condition{{Type: "Accepted", Status: metav1.ConditionTrue, Reason: "NodeFound", Message: "found"}}
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"drain", "-node", "worker-a"}, &stdout, &stderr); rc != 0 || !strings.HasSuffix(stdout.String(), "\n  Accepted True NodeFound: found\n") {
		t.Errorf("again: exit %d, stdout %q, stderr %q", rc, &stdout, &stderr)
	}
	if len(f) != 2 {
		t.Errorf("%d requests, want 2", len(f))
	}
}

func TestMainDrainRefused(t *testing.T) {
	f := fakeDrains{}
	useDrains(t, f)
	for _, c := range []struct {
		args []string
		rc   int
		want string
	}{
		{nil, 2, "give one of -relay and -node"},
		{[]string{"-relay", "relay-a/relay-1", "-node", "worker-a"}, 2, "give one of -relay and -node"},
		{[]string{"-relay", "relay-1"}, 2, `-relay "relay-1" is not NAMESPACE/NAME`},
		{[]string{"-relay", "relay-a/relay-2"}, 1, "no Pod relay-2 in namespace relay-a"},
	} {
		var stdout, stderr bytes.Buffer
		if rc := Main(append([]string{"drain"}, c.args...), &stdout, &stderr); rc != c.rc || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%q: exit %d, stderr %q; want %d and %q", c.args, rc, &stderr, c.rc, c.want)
		}
	}
	if len(f) > 0 {
		t.Errorf("requests %v, want none", f)
	}
}

// end-calls and force-stop change the request drain created, also after a
// conflict.
func TestMainEndCallsForceStop(t *testing.T) {
	f := fakeDrains{}
	useDrains(t, f)
	args := []string{"-relay", "relay-a/relay-1"}
	var stdout, stderr bytes.Buffer
	if rc := Main(append([]string{"end-calls"}, args...), &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "run drain first") {
		t.Errorf("end-calls before drain: exit %d, stderr %q", rc, &stderr)
	}
	name := v1alpha1.RelayDrainName(v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "relay-a", Name: "relay-1", UID: "uid-1"}})
	for _, c := range []struct {
		cmd       string
		conflicts int
		endCalls  int64
		force     bool
	}{
		{"drain", 0, 0, false},
		{"end-calls", 1, 1, false},
		{"end-calls", 0, 2, false},
		{"force-stop", 1, 2, true},
	} {
		conflicts = c.conflicts
		if rc := Main(append([]string{c.cmd}, args...), &stdout, &stderr); rc != 0 {
			t.Fatalf("%s: exit %d, stderr %q", c.cmd, rc, &stderr)
		}
		if s := f[name].Spec; s.EndCalls != c.endCalls || s.Force != c.force || conflicts > 0 {
			t.Errorf("%s: endCalls %d, force %v, %d conflicts left; want %d, %v, 0", c.cmd, s.EndCalls, s.Force, conflicts, c.endCalls, c.force)
		}
	}
}
