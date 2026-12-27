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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupName is the API group of the dra.voip types.
const GroupName = "dra.voip"

// SchemeGroupVersion is the group and version of this package.
var SchemeGroupVersion = schema.GroupVersion{Group: GroupName, Version: "v1alpha1"}

var (
	// SchemeBuilder registers the types of this package.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)
	// AddToScheme adds the types of this package to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

func addKnownTypes(s *runtime.Scheme) error {
	s.AddKnownTypes(SchemeGroupVersion, &EndpointOwnership{}, &EndpointOwnershipList{},
		&RelayEpoch{}, &RelayEpochList{}, &BlockQuarantine{}, &BlockQuarantineList{},
		&HolderRelease{}, &HolderReleaseList{}, &ControlTerm{}, &ControlTermList{},
		&SetAuthority{}, &SetAuthorityList{}, &RelayDrain{}, &RelayDrainList{}, &Relay{}, &RelayList{},
		&AddressPartition{}, &AddressPartitionList{})
	metav1.AddToGroupVersion(s, SchemeGroupVersion)
	return nil
}
