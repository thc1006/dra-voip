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

package v1alpha1

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func TestSchemeKinds(t *testing.T) {
	s := runtime.NewScheme()
	if err := AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"EndpointOwnership", "EndpointOwnershipList", "RelayEpoch", "RelayEpochList",
		"BlockQuarantine", "BlockQuarantineList", "HolderRelease", "HolderReleaseList",
		"ControlTerm", "ControlTermList", "SetAuthority", "SetAuthorityList",
		"RelayDrain", "RelayDrainList", "Relay", "RelayList", "AddressPartition", "AddressPartitionList"} {
		if !s.Recognizes(SchemeGroupVersion.WithKind(kind)) {
			t.Errorf("scheme does not know %s in %s", kind, SchemeGroupVersion)
		}
	}
	if SchemeGroupVersion.String() != "dra.voip/v1alpha1" {
		t.Errorf("group version = %s, want dra.voip/v1alpha1", SchemeGroupVersion)
	}
}
