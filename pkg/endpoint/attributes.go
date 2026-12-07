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

package endpoint

import resourceapi "k8s.io/api/resource/v1"

// DriverName is the DRA driver's name and the domain of its attributes.
const DriverName = "dra.voip"

// DevicesPerSlice is the most devices a ResourceSlice holds when they have
// taints.
const DevicesPerSlice = 64

// Attributes returns the attributes of b's device. Their names are
// unqualified: the driver's domain is implied, and the ResourceSlice
// controller of 1.38 refuses names qualified with it.
func Attributes(b Block) map[resourceapi.QualifiedName]resourceapi.DeviceAttribute {
	return map[resourceapi.QualifiedName]resourceapi.DeviceAttribute{
		"schema":           {StringValue: new("v2")},
		"realm":            {StringValue: new(b.Realm)},
		"localIP":          {StringValue: new(b.LocalIP.String())},
		"advertisedIP":     {StringValue: new(b.AdvertisedIP.String())},
		"mediaFirst":       {IntValue: new(int64(b.MediaFirst))},
		"mediaLast":        {IntValue: new(int64(b.MediaLast))},
		"gateIngressPort":  {IntValue: new(int64(b.GateIngress.Port))},
		"relayBackendPort": {IntValue: new(int64(b.RelayBackend.Port))},
		"kamailioSetID":    {IntValue: new(int64(b.KamailioSetID))},
		"authority":        {StringValue: new(string(b.Authority))},
	}
}
