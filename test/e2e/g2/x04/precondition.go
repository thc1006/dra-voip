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

package x04

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Precondition judges x04-precondition from slices.json, the
// ResourceSlices that the driver kept before the first relay: the cluster
// has two blocks of dra.voip, both on worker-a at 10.77.0.11 with 4 media
// ports, so that relay C can only wait for relay A's block.
func Precondition(dir string) (g1.Observation, error) {
	b, err := os.ReadFile(filepath.Join(dir, "slices.json"))
	if err != nil {
		return g1.Observation{}, err
	}
	var l resourceapi.ResourceSliceList
	if err := json.Unmarshal(b, &l); err != nil {
		return g1.Observation{}, fmt.Errorf("slices.json: %w", err)
	}
	var voids []string
	n := 0
	for _, s := range l.Items {
		if s.Spec.Driver != endpoint.DriverName {
			continue
		}
		for _, d := range s.Spec.Devices {
			n++
			node, ip, ports := "", "", int64(0)
			if s.Spec.NodeName != nil {
				node = *s.Spec.NodeName
			}
			if v := d.Attributes["localIP"].StringValue; v != nil {
				ip = *v
			}
			if f, l := d.Attributes["mediaFirst"].IntValue, d.Attributes["mediaLast"].IntValue; f != nil && l != nil {
				ports = *l - *f + 1
			}
			if node != "worker-a" || ip != "10.77.0.11" || ports != 4 {
				voids = append(voids, fmt.Sprintf("block %s is on %q at %q with %d media ports, not on worker-a at 10.77.0.11 with 4", d.Name, node, ip, ports))
			}
		}
	}
	if n != 2 {
		voids = append(voids, fmt.Sprintf("the cluster has %d blocks of %s, not 2", n, endpoint.DriverName))
	}
	return g1.NewObservation("x04-precondition", nil, voids), nil
}
