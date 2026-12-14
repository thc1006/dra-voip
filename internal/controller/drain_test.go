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

package controller

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeRequests holds RelayDrains and keeps the status written.
type fakeRequests struct {
	items []v1alpha1.RelayDrain
}

func (f *fakeRequests) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayDrainList, error) {
	return (&v1alpha1.RelayDrainList{Items: f.items}).DeepCopy(), nil
}

func (f *fakeRequests) UpdateStatus(_ context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	i := slices.IndexFunc(f.items, func(o v1alpha1.RelayDrain) bool { return o.Name == rd.Name })
	f.items[i].Status = *rd.Status.DeepCopy()
	return rd, nil
}

// conditions lists the conditions of the first request as type=status
// and reason.
func conditions(f *fakeRequests) string {
	var s []string
	for _, c := range f.items[0].Status.Conditions {
		s = append(s, fmt.Sprintf("%s=%s %s", c.Type, c.Status, c.Reason))
	}
	return strings.Join(s, ", ")
}

// newDrainer has a request to drain the relay of podUID, whose
// RelayEpoch is in phase and whose set 7 is edited by edit.
func newDrainer(phase string, edit func(*v1alpha1.SetAuthoritySpec)) (*Drainer, *fakeRequests, *fakeEpochs, *fakeSets) {
	reqs := &fakeRequests{items: []v1alpha1.RelayDrain{{ObjectMeta: metav1.ObjectMeta{Name: "rd-1", Generation: 1},
		Spec: v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "voip-ns1", Name: "relay-1", UID: podUID}},
			Requester: "admin"}}}}
	epochs := &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch(phase)}}
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(edit)}}
	d := &Drainer{Requests: reqs, Epochs: epochs, Sets: sets, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return d, reqs, epochs, sets
}

// The Drainer writes a registered set as no candidate and drained, with
// its term and the next revision, and the Registrar then leaves the set
// out of the candidates, also once the relay Pod is Ready.
func TestDrainWritesSet(t *testing.T) {
	candidate := registered(5, 4)
	candidate.Candidate = true
	deposed := registered(4, 5)
	deposed.Drained = true
	for _, c := range []struct {
		name, phase string
		set         v1alpha1.SetAuthoritySpec
		revision    int64
	}{
		{name: "a candidate", phase: "Registrable", set: candidate, revision: 5},
		// The Registrar would make it a candidate once the Pod is Ready.
		{name: "registered, no candidate yet", phase: "Registrable", set: registered(5, 4), revision: 5},
		// The executor refuses term 4, and the Registrar writes no set of
		// a Draining epoch.
		{name: "drained by a deposed leader", phase: "Draining", set: deposed, revision: 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _, epochs, sets := newDrainer(c.phase, func(s *v1alpha1.SetAuthoritySpec) { *s = c.set })
			r := &Registrar{Epochs: epochs, Sets: sets, Pods: fake.NewClientset(readyPod()).CoreV1(), Namespaces: []string{"voip-ns1"}, Log: d.Log}
			want := registered(5, c.revision)
			want.Drained = true
			for range 2 {
				d.sync(t.Context(), 5)
				r.sync(t.Context(), 5)
			}
			if !slices.Equal(sets.writes, []v1alpha1.SetAuthoritySpec{want}) {
				t.Errorf("set writes %+v, want only %+v", sets.writes, want)
			}
		})
	}
}

// A set not yet registered for the epoch is no candidate, but would
// become one: the drain waits for the Registrar.
func TestDrainPhases(t *testing.T) {
	for _, phase := range []string{"Serving", "Registrable"} {
		t.Run(phase, func(t *testing.T) {
			d, reqs, _, sets := newDrainer(phase, nil)
			d.sync(t.Context(), 5)
			if got, want := conditions(reqs), "Accepted=True RelayEpochFound"; got != want || len(sets.writes) > 0 {
				t.Errorf("conditions %q, set writes %+v; want %q and none", got, sets.writes, want)
			}
		})
	}
}

// The error of a request is logged once, and again when it comes back
// after a pass without it.
func TestDrainLogsOnce(t *testing.T) {
	d, _, _, sets := newDrainer("Registrable", nil)
	var log bytes.Buffer
	d.Log = slog.New(slog.NewTextHandler(&log, nil))
	set := sets.sets["set-7"]
	for _, missing := range []bool{true, true, false, true} {
		sets.sets = map[string]*v1alpha1.SetAuthority{"set-7": set}
		if missing {
			sets.sets = nil
		}
		d.sync(t.Context(), 5)
	}
	if n := strings.Count(log.String(), `setauthorities.dra.voip \"set-7\" not found`); n != 2 {
		t.Errorf("log after four passes %q, want set-7 not found twice", log.String())
	}
}
