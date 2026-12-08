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
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
