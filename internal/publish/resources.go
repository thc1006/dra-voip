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

// Package publish turns the node's endpoint blocks into the ResourceSlices
// of its pool.
package publish

import (
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Entry is a block the node publishes, under its device name and state.
type Entry struct {
	Name   string
	Block  endpoint.Block
	State  string
	Frozen bool // an Available block is published Frozen
}

// stateKey is the key of the taint that names a device's state.
const stateKey = "dra.voip/state"

// Resources returns the node's pool, named after the node: a device per
// entry in order, 64 to a slice, and one empty slice when there are no
// devices, so the pool stays. A device's dra.voip/state taint names
// its state, or Frozen for an Available block of a Frozen entry; only
// an Available block of an entry not Frozen has none. Retired blocks are
// left out.
func Resources(node string, entries []Entry) resourceslice.DriverResources {
	var devices []resourceapi.Device
	for _, e := range entries {
		if e.State == "Retired" {
			continue
		}
		d := resourceapi.Device{Name: e.Name, Attributes: endpoint.Attributes(e.Block)}
		state := e.State
		if state == "Available" && e.Frozen {
			state = "Frozen"
		}
		if state != "Available" {
			d.Taints = []resourceapi.DeviceTaint{{Key: stateKey, Value: state, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
		}
		devices = append(devices, d)
	}
	var pool resourceslice.Pool
	for {
		n := min(len(devices), endpoint.DevicesPerSlice)
		pool.Slices = append(pool.Slices, resourceslice.Slice{Devices: devices[:n]})
		devices = devices[n:]
		if len(devices) == 0 {
			break
		}
	}
	return resourceslice.DriverResources{Pools: map[string]resourceslice.Pool{node: pool}}
}
