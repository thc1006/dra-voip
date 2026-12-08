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
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	k8stesting "k8s.io/client-go/testing"
)

func TestRelayInput(t *testing.T) {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: inputName, Namespace: "voip-ns1"}, Data: map[string]string{
		"relay-1": "worker", "relay-2": "", "relay-3": "worker,worker2",
		"Relay-4": "", "relay-5": "worker,,worker2", "relay-6": "worker 2",
	}}
	relays, errs := relayInput(cm)
	want := map[string][]string{"relay-1": {"worker"}, "relay-2": nil, "relay-3": {"worker", "worker2"}}
	if !reflect.DeepEqual(relays, want) {
		t.Errorf("relays %q, want %q", relays, want)
	}
	if len(errs) != 3 {
		t.Errorf("errors %v, want one for each of Relay-4, relay-5 and relay-6", errs)
	}
}

func TestMarkerKeyNeverARelayName(t *testing.T) {
	relays, errs := relayInput(&corev1.ConfigMap{Data: map[string]string{markerKey: ""}})
	if len(relays) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Error(), "not a Pod name") {
		t.Errorf("relays %q, errors %v; want none and one error", relays, errs)
	}
}

func input(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: inputName, Namespace: "voip-ns1"}, Data: data}
}

// pods returns voip-ns1's Pods by name, each with its UID and its
// admitted-by-ledger.
func pods(t *testing.T, c kubernetes.Interface) map[string]string {
	t.Helper()
	list, err := c.CoreV1().Pods("voip-ns1").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, p := range list.Items {
		m[p.Name] = string(p.UID) + " " + p.Annotations[admittedByAnnotation]
	}
	return m
}

func ledgerData(t *testing.T, c kubernetes.Interface) map[string]string {
	t.Helper()
	l, err := c.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), ledgerName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return l.Data
}

func TestRelaysCreated(t *testing.T) {
	c := cluster(ledger(nil), input(map[string]string{"relay-1": "worker", "relay-2": ""}))
	r := NewRelays(c, images, quiet)
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	// The marker is written at 101, the template created at 102, the
	// names admitted at 103 and 104, and their Pods created in that order.
	want := map[string]string{"relay-1": "uid-105 ledger-1/103", "relay-2": "uid-106 ledger-1/104"}
	if got := pods(t, c); !maps.Equal(got, want) {
		t.Errorf("Pods %q, want %q", got, want)
	}
	if got, want := ledgerData(t, c), map[string]string{markerKey: "ledger-1", "relay-1": "uid-105", "relay-2": "uid-106"}; !maps.Equal(got, want) {
		t.Errorf("ledger %q, want %q", got, want)
	}
}

// TestAdmissionPointIsReservation restarts the controller after each of
// the three steps of relay-1. Its Pod is created at most once, and never
// again once deleted.
func TestAdmissionPointIsReservation(t *testing.T) {
	for _, tc := range []struct {
		step int
		want map[string]string
	}{
		{1, map[string]string{markerKey: "ledger-1", "relay-1": ""}},
		{2, map[string]string{markerKey: "ledger-1", "relay-1": "uid-104"}},
		{3, map[string]string{markerKey: "ledger-1", "relay-1": "uid-104"}},
	} {
		c := cluster(ledger(nil), input(map[string]string{"relay-1": ""}))
		crash := true
		c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return crash && tc.step == 1, nil, errors.New("crash")
		})
		c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
			uid := a.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).Data["relay-1"]
			return crash && tc.step == 2 && uid != "", nil, errors.New("crash")
		})
		if err := NewRelays(c, images, quiet).sync(t.Context(), "voip-ns1"); (err != nil) != (tc.step < 3) {
			t.Errorf("crash after step %d: sync %v", tc.step, err)
		}
		crash = false
		if tc.step == 3 {
			if err := c.CoreV1().Pods("voip-ns1").Delete(t.Context(), "relay-1", metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		restarted := NewRelays(c, images, quiet)
		for range 2 {
			if err := restarted.sync(t.Context(), "voip-ns1"); err != nil {
				t.Errorf("crash after step %d: sync after the restart: %v", tc.step, err)
			}
		}
		if got := ledgerData(t, c); !maps.Equal(got, tc.want) {
			t.Errorf("crash after step %d: ledger %q, want %q", tc.step, got, tc.want)
		}
		if got := pods(t, c); len(got) != 0 && tc.step != 2 || len(got) != 1 && tc.step == 2 {
			t.Errorf("crash after step %d: Pods %q", tc.step, got)
		}
	}
}

func TestRelayLeftOutKeepsPod(t *testing.T) {
	c := cluster(ledger(nil), input(map[string]string{"relay-1": ""}))
	r := NewRelays(c, images, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CoreV1().ConfigMaps("voip-ns1").Update(t.Context(), input(nil), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if got := pods(t, c); len(got) != 1 {
		t.Errorf("Pods %q, want relay-1", got)
	}
}
