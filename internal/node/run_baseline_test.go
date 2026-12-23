//go:build linux && dravoip_baseline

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

package node

import (
	"net/http"
	"os"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The baseline build starts no kubelet plugin and publishes nothing; its
// /readyz turns 200 once a round concluded, with a record of the node's
// own or without one.
func TestBaselineRunReadyWhenStarted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record bool
	}{{name: "no record"}, {name: "record", record: true}} {
		t.Run(tc.name, func(t *testing.T) {
			tn := newTestNode(t)
			if tc.record {
				tn.api.eo = testEO()
				tn.api.put(v1alpha1.EndpointOwnershipStatus{})
			}
			r := startRun(t, tn)
			r.waitReadyz(t, http.StatusOK, publishWait)
			if ents, err := os.ReadDir(r.registrar); err != nil || len(ents) > 0 {
				t.Errorf("registrar directory %v, %v; want empty", ents, err)
			}
			list, err := r.kube.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{})
			if err != nil || len(list.Items) > 0 {
				t.Errorf("ResourceSlices %+v, %v; want none", list, err)
			}
		})
	}
}
