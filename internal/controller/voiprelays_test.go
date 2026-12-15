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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
