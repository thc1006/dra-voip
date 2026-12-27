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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const (
	reResource = "relayepochs"
	bqResource = "blockquarantines"
	hrResource = "holderreleases"
	ctResource = "controlterms"
	saResource = "setauthorities"
	rlResource = "relays"
	apResource = "addresspartitions"
)

// RelayEpochs has the verbs the node is granted on RelayEpoch: no update
// of the spec and no patch.
type RelayEpochs struct {
	c  rest.Interface
	pc runtime.ParameterCodec
}

// NewRelayEpochs returns a client of RelayEpoch objects.
func NewRelayEpochs(cfg *rest.Config) (*RelayEpochs, error) {
	c, pc, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &RelayEpochs{c, pc}, nil
}

// Create creates re.
func (r *RelayEpochs) Create(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	return do(ctx, r.c.Post().Resource(reResource).Body(re), &v1alpha1.RelayEpoch{})
}

// Get reads the RelayEpoch name.
func (r *RelayEpochs) Get(ctx context.Context, name string) (*v1alpha1.RelayEpoch, error) {
	return do(ctx, r.c.Get().Resource(reResource).Name(name), &v1alpha1.RelayEpoch{})
}

// List lists RelayEpoch objects.
func (r *RelayEpochs) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	return do(ctx, r.c.Get().Resource(reResource).VersionedParams(&opts, r.pc), &v1alpha1.RelayEpochList{})
}

// Watch watches RelayEpoch objects.
func (r *RelayEpochs) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	opts.Watch = true
	return r.c.Get().Resource(reResource).VersionedParams(&opts, r.pc).Watch(ctx)
}

// Delete deletes the RelayEpoch name.
func (r *RelayEpochs) Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error {
	return r.c.Delete().Resource(reResource).Name(name).Body(&opts).Do(ctx).Error()
}

// UpdateStatus puts the status of re, conditional on its resourceVersion.
func (r *RelayEpochs) UpdateStatus(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	return do(ctx, r.c.Put().Resource(reResource).Name(re.Name).SubResource("status").Body(re), &v1alpha1.RelayEpoch{})
}

// BlockQuarantines has the verbs the node is granted on BlockQuarantine.
type BlockQuarantines struct {
	c  rest.Interface
	pc runtime.ParameterCodec
}

// NewBlockQuarantines returns a client of BlockQuarantine objects.
func NewBlockQuarantines(cfg *rest.Config) (*BlockQuarantines, error) {
	c, pc, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &BlockQuarantines{c, pc}, nil
}

// Create creates bq.
func (b *BlockQuarantines) Create(ctx context.Context, bq *v1alpha1.BlockQuarantine) (*v1alpha1.BlockQuarantine, error) {
	return do(ctx, b.c.Post().Resource(bqResource).Body(bq), &v1alpha1.BlockQuarantine{})
}

// Get reads the BlockQuarantine name.
func (b *BlockQuarantines) Get(ctx context.Context, name string) (*v1alpha1.BlockQuarantine, error) {
	return do(ctx, b.c.Get().Resource(bqResource).Name(name), &v1alpha1.BlockQuarantine{})
}

// List lists BlockQuarantine objects.
func (b *BlockQuarantines) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.BlockQuarantineList, error) {
	return do(ctx, b.c.Get().Resource(bqResource).VersionedParams(&opts, b.pc), &v1alpha1.BlockQuarantineList{})
}

// HolderReleases has the verbs dra-voip-plan and dra-voip-node use on
// HolderRelease: dra-voip-plan creates and reads one, the node lists them
// and writes the status.
type HolderReleases struct {
	c  rest.Interface
	pc runtime.ParameterCodec
}

// NewHolderReleases returns a client of HolderRelease objects.
func NewHolderReleases(cfg *rest.Config) (*HolderReleases, error) {
	c, pc, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &HolderReleases{c, pc}, nil
}

// Create creates hr.
func (h *HolderReleases) Create(ctx context.Context, hr *v1alpha1.HolderRelease) (*v1alpha1.HolderRelease, error) {
	return do(ctx, h.c.Post().Resource(hrResource).Body(hr), &v1alpha1.HolderRelease{})
}

// Get reads the HolderRelease name.
func (h *HolderReleases) Get(ctx context.Context, name string) (*v1alpha1.HolderRelease, error) {
	return do(ctx, h.c.Get().Resource(hrResource).Name(name), &v1alpha1.HolderRelease{})
}

// List lists HolderRelease objects.
func (h *HolderReleases) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.HolderReleaseList, error) {
	return do(ctx, h.c.Get().Resource(hrResource).VersionedParams(&opts, h.pc), &v1alpha1.HolderReleaseList{})
}

// UpdateStatus puts the status of hr, conditional on its resourceVersion.
func (h *HolderReleases) UpdateStatus(ctx context.Context, hr *v1alpha1.HolderRelease) (*v1alpha1.HolderRelease, error) {
	return do(ctx, h.c.Put().Resource(hrResource).Name(hr.Name).SubResource("status").Body(hr), &v1alpha1.HolderRelease{})
}

// ControlTerms has the verbs voip-controller and the Kamailio executor
// use on ControlTerm: voip-controller raises the term, the executor writes
// the status.
type ControlTerms struct {
	c rest.Interface
}

// NewControlTerms returns a client of ControlTerm objects.
func NewControlTerms(cfg *rest.Config) (*ControlTerms, error) {
	c, _, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &ControlTerms{c}, nil
}

// Get reads the ControlTerm name.
func (t *ControlTerms) Get(ctx context.Context, name string) (*v1alpha1.ControlTerm, error) {
	return do(ctx, t.c.Get().Resource(ctResource).Name(name), &v1alpha1.ControlTerm{})
}

// Update puts the spec of ct, conditional on its resourceVersion.
func (t *ControlTerms) Update(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	return do(ctx, t.c.Put().Resource(ctResource).Name(ct.Name).Body(ct), &v1alpha1.ControlTerm{})
}

// UpdateStatus puts the status of ct, conditional on its resourceVersion.
func (t *ControlTerms) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	return do(ctx, t.c.Put().Resource(ctResource).Name(ct.Name).SubResource("status").Body(ct), &v1alpha1.ControlTerm{})
}

// SetAuthorities has the verbs dra-voip-plan, voip-controller and the
// Kamailio executor use on SetAuthority: dra-voip-plan creates and retires
// them, voip-controller writes the rest of the spec, the executor the status.
type SetAuthorities struct {
	c  rest.Interface
	pc runtime.ParameterCodec
}

// NewSetAuthorities returns a client of SetAuthority objects.
func NewSetAuthorities(cfg *rest.Config) (*SetAuthorities, error) {
	c, pc, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &SetAuthorities{c, pc}, nil
}

// Create creates sa.
func (s *SetAuthorities) Create(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	return do(ctx, s.c.Post().Resource(saResource).Body(sa), &v1alpha1.SetAuthority{})
}

// Get reads the SetAuthority name.
func (s *SetAuthorities) Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error) {
	return do(ctx, s.c.Get().Resource(saResource).Name(name), &v1alpha1.SetAuthority{})
}

// List lists SetAuthority objects.
func (s *SetAuthorities) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	return do(ctx, s.c.Get().Resource(saResource).VersionedParams(&opts, s.pc), &v1alpha1.SetAuthorityList{})
}

// UpdateStatus puts the status of sa, conditional on its resourceVersion.
func (s *SetAuthorities) UpdateStatus(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	return do(ctx, s.c.Put().Resource(saResource).Name(sa.Name).SubResource("status").Body(sa), &v1alpha1.SetAuthority{})
}

// Update puts the spec of sa, conditional on its resourceVersion.
func (s *SetAuthorities) Update(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	return do(ctx, s.c.Put().Resource(saResource).Name(sa.Name).Body(sa), &v1alpha1.SetAuthority{})
}

// Relays has the verbs voip-controller uses on Relay, in namespace ns.
type Relays struct {
	c  rest.Interface
	pc runtime.ParameterCodec
}

// NewRelays returns a client of Relay objects.
func NewRelays(cfg *rest.Config) (*Relays, error) {
	c, pc, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Relays{c, pc}, nil
}

// List lists the Relay objects of ns.
func (r *Relays) List(ctx context.Context, ns string, opts metav1.ListOptions) (*v1alpha1.RelayList, error) {
	return do(ctx, r.c.Get().Namespace(ns).Resource(rlResource).VersionedParams(&opts, r.pc), &v1alpha1.RelayList{})
}

// Watch watches the Relay objects of ns.
func (r *Relays) Watch(ctx context.Context, ns string, opts metav1.ListOptions) (watch.Interface, error) {
	opts.Watch = true
	return r.c.Get().Namespace(ns).Resource(rlResource).VersionedParams(&opts, r.pc).Watch(ctx)
}

// UpdateStatus puts the status of rl, conditional on its resourceVersion.
func (r *Relays) UpdateStatus(ctx context.Context, rl *v1alpha1.Relay) (*v1alpha1.Relay, error) {
	return do(ctx, r.c.Put().Namespace(rl.Namespace).Resource(rlResource).Name(rl.Name).SubResource("status").Body(rl), &v1alpha1.Relay{})
}

// AddressPartitions has the verbs dra-voip-plan and dra-voip-node use on
// AddressPartition: dra-voip-plan writes one, the node reads it.
type AddressPartitions struct {
	c rest.Interface
}

// NewAddressPartitions returns a client of AddressPartition objects.
func NewAddressPartitions(cfg *rest.Config) (*AddressPartitions, error) {
	c, _, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &AddressPartitions{c}, nil
}

// Create creates ap.
func (a *AddressPartitions) Create(ctx context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error) {
	return do(ctx, a.c.Post().Resource(apResource).Body(ap), &v1alpha1.AddressPartition{})
}

// Get reads the AddressPartition name.
func (a *AddressPartitions) Get(ctx context.Context, name string) (*v1alpha1.AddressPartition, error) {
	return do(ctx, a.c.Get().Resource(apResource).Name(name), &v1alpha1.AddressPartition{})
}

// Update puts the spec of ap, conditional on its resourceVersion.
func (a *AddressPartitions) Update(ctx context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error) {
	return do(ctx, a.c.Put().Resource(apResource).Name(ap.Name).Body(ap), &v1alpha1.AddressPartition{})
}
