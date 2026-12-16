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
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"
)

// warnings records each Warning Event as its reason and message.
type warnings []string

func (w *warnings) warn(_ context.Context, reason, msg string) error {
	*w = append(*w, reason+": "+msg)
	return nil
}

// A voip-relays left from a release before the Relay gets one Warning
// Event for the names the ledger lacks.
func TestVoipRelaysIgnoredWarned(t *testing.T) {
	for _, tc := range []struct {
		name   string
		input  map[string]string
		relays []string
		want   []string
	}{
		{"no voip-relays", nil, nil, nil},
		{"each name in the ledger", map[string]string{"relay-1": ""}, nil, nil},
		{"a name a Relay asks for", map[string]string{"relay-2": "worker"}, []string{"relay-2"}, nil},
		{"names the ledger lacks", map[string]string{"relay-1": "", "relay-3": "worker", "relay-2": ""}, nil,
			[]string{"VoipRelaysIgnored: voip-ns1: voip-relays names relay-2, relay-3, which this release does not read: ask for each with a Relay"}},
	} {
		objs := []runtime.Object{ledger(map[string]string{markerKey: "ledger-1", "relay-1": relayUID(1)})}
		if tc.input != nil {
			objs = append(objs, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: "voip-ns1"}, Data: tc.input})
		}
		rl := new(fakeRelays)
		for _, name := range tc.relays {
			rl.add(name)
		}
		var w warnings
		r := NewRelays(cluster(objs...), rl, images, w.warn, quiet)
		for range 2 {
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(w, tc.want) {
			t.Errorf("%s: events %q, want %q", tc.name, w, tc.want)
		}
	}
}

// ignored returns the VoipRelaysIgnored Events of w.
func (w warnings) ignored() []string {
	var got []string
	for _, e := range w {
		if strings.HasPrefix(e, "VoipRelaysIgnored: ") {
			got = append(got, e)
		}
	}
	return got
}

// A name whose ledger write failed is not listed: the next sync admits it.
func TestVoipRelaysNotWarnedWhenAdmitFails(t *testing.T) {
	input := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: "voip-ns1"}, Data: map[string]string{"relay-2": ""}}
	c := cluster(ledger(map[string]string{markerKey: "ledger-1"}), input)
	refuse := true
	c.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return refuse, nil, apierrors.NewTooManyRequests("refused", 0)
	})
	rl := new(fakeRelays)
	rl.add("relay-2")
	var w warnings
	r := NewRelays(c, rl, images, w.warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err == nil {
		t.Fatal("sync with the ledger write refused: no error")
	}
	refuse = false
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if got := w.ignored(); len(got) > 0 {
		t.Errorf("events %q, want none for relay-2, which a Relay asks for", got)
	}
}

// A name added to voip-relays after a sync that found nothing is listed.
func TestVoipRelaysWarnedWhenAddedLater(t *testing.T) {
	c := cluster(ledger(map[string]string{markerKey: "ledger-1"}))
	var w warnings
	r := NewRelays(c, new(fakeRelays), images, w.warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	input := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: "voip-ns1"}, Data: map[string]string{"relay-9": ""}}
	if _, err := c.CoreV1().ConfigMaps("voip-ns1").Create(t.Context(), input, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	want := []string{"VoipRelaysIgnored: voip-ns1: voip-relays names relay-9, which this release does not read: ask for each with a Relay"}
	if got := w.ignored(); !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// Each namespace gets its own Event.
func TestVoipRelaysWarnedPerNamespace(t *testing.T) {
	var objs []runtime.Object
	for _, ns := range []string{"voip-ns1", "voip-ns2"} {
		l := ledger(map[string]string{markerKey: "ledger-" + ns})
		l.Namespace, l.UID = ns, types.UID("ledger-"+ns)
		objs = append(objs, l, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: ns}, Data: map[string]string{"relay-9": ""}})
	}
	var w warnings
	r := NewRelays(cluster(objs...), new(fakeRelays), images, w.warn, quiet)
	for _, ns := range []string{"voip-ns1", "voip-ns2"} {
		if err := r.sync(t.Context(), ns); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.ignored(); len(got) != 2 || !strings.HasPrefix(got[0], "VoipRelaysIgnored: voip-ns1:") || !strings.HasPrefix(got[1], "VoipRelaysIgnored: voip-ns2:") {
		t.Errorf("events %q, want one for voip-ns1 and one for voip-ns2", got)
	}
}

// A refused Pod Create keeps no Event back once every Relay is admitted.
func TestVoipRelaysWarnedWhilePodsRefused(t *testing.T) {
	input := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: "voip-ns1"}, Data: map[string]string{"relay-9": ""}}
	c := cluster(ledger(map[string]string{markerKey: "ledger-1"}), input)
	c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTooManyRequests("refused", 0)
	})
	rl := new(fakeRelays)
	rl.add("relay-1")
	var w warnings
	r := NewRelays(c, rl, images, w.warn, quiet)
	for i := range 3 {
		if err := r.sync(t.Context(), "voip-ns1"); err == nil {
			t.Fatalf("sync %d with Pods refused: no error", i+1)
		}
	}
	want := []string{"VoipRelaysIgnored: voip-ns1: voip-relays names relay-9, which this release does not read: ask for each with a Relay"}
	if got := w.ignored(); !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// A Relay created after admit's List is not listed: the next sync admits it.
func TestVoipRelaysNotWarnedForNewRelay(t *testing.T) {
	input := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: "voip-ns1"}, Data: map[string]string{"relay-5": ""}}
	c := cluster(ledger(map[string]string{markerKey: "ledger-1"}), input)
	rl := new(fakeRelays)
	rl.add("relay-1")
	added := false
	c.PrependReactor("get", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.GetAction).GetName() == "voip-relays" && !added {
			rl.add("relay-5")
			added = true
		}
		return false, nil, nil
	})
	var w warnings
	r := NewRelays(c, rl, images, w.warn, quiet)
	for i := range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatalf("sync %d: %v", i+1, err)
		}
	}
	if _, ok := ledgerData(t, c)["relay-5"]; !ok {
		t.Error("relay-5 is not in the ledger after two syncs")
	}
	if got := w.ignored(); len(got) > 0 {
		t.Errorf("events %q, want none for relay-5, which a Relay asks for", got)
	}
}
