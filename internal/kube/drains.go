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

package kube

import (
	"context"
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const rdResource = "relaydrains"

// RelayDrains has the verbs voip-controller is granted on RelayDrain: it
// reads the requests and writes their status.
type RelayDrains struct {
	c  rest.Interface
	pc runtime.ParameterCodec
}

// NewRelayDrains returns a client of RelayDrain objects.
func NewRelayDrains(cfg *rest.Config) (*RelayDrains, error) {
	c, pc, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &RelayDrains{c, pc}, nil
}

// List lists RelayDrain objects.
func (d *RelayDrains) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayDrainList, error) {
	return do(ctx, d.c.Get().Resource(rdResource).VersionedParams(&opts, d.pc), &v1alpha1.RelayDrainList{})
}

// UpdateStatus puts the status of rd, conditional on its resourceVersion.
func (d *RelayDrains) UpdateStatus(ctx context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	return do(ctx, d.c.Put().Resource(rdResource).Name(rd.Name).SubResource("status").Body(rd), &v1alpha1.RelayDrain{})
}

// EpochDrains writes the spec.drain of RelayEpoch objects, which only
// voip-controller may.
type EpochDrains struct {
	c rest.Interface
}

// NewEpochDrains returns a client that writes spec.drain.
func NewEpochDrains(cfg *rest.Config) (*EpochDrains, error) {
	c, _, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &EpochDrains{c}, nil
}

// Patch merges d into the spec.drain of the RelayEpoch name.
func (e *EpochDrains) Patch(ctx context.Context, name string, d v1alpha1.Drain) (*v1alpha1.RelayEpoch, error) {
	body, err := json.Marshal(map[string]any{"spec": map[string]any{"drain": d}})
	if err != nil {
		return nil, err
	}
	return do(ctx, e.c.Patch(types.MergePatchType).Resource(reResource).Name(name).Body(body), &v1alpha1.RelayEpoch{})
}
