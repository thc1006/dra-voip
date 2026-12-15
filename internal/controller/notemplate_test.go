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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A namespace without Relay objects gets no claim template, and its new
// ledger stays without the marker.
func TestNoRelaysNoTemplate(t *testing.T) {
	c := cluster(ledger(nil))
	r := NewRelays(c, new(fakeRelays), images, new(events).warn, quiet)
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	list, err := c.ResourceV1().ResourceClaimTemplates("voip-ns1").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) > 0 {
		t.Errorf("claim templates %+v, want none", list.Items)
	}
	if l := ledgerData(t, c); len(l) > 0 {
		t.Errorf("ledger %q, want it empty", l)
	}
}
