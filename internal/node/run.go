//go:build linux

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
	"fmt"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// owned returns the record of all whose last owner is node, or nil
// without one. A node with more than one record is not supported yet.
func owned(all []v1alpha1.EndpointOwnership, node string) (*v1alpha1.EndpointOwnership, error) {
	var mine []*v1alpha1.EndpointOwnership
	for i, eo := range all {
		if o := eo.Spec.Owners; len(o) > 0 && o[len(o)-1].NodeName == node {
			mine = append(mine, &all[i])
		}
	}
	switch len(mine) {
	case 0:
		return nil, nil
	case 1:
		return mine[0], nil
	}
	return nil, fmt.Errorf("node %s owns %d records; one is supported", node, len(mine))
}
