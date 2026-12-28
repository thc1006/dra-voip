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

package executor

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Ctl calls RPCs over Kamailio's ctl socket; *binrpc.Client is one.
type Ctl interface {
	Call(ctx context.Context, method string, params ...any) ([]binrpc.Value, error)
}

// ControlTerms is what the executor uses of the ControlTerm API;
// *kube.ControlTerms is one.
type ControlTerms interface {
	Get(ctx context.Context, name string) (*v1alpha1.ControlTerm, error)
	UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error)
}

// SetAuthorities is what the executor uses of the SetAuthority API;
// *kube.SetAuthorities is one.
type SetAuthorities interface {
	Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error)
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.SetAuthorityList, error)
	UpdateStatus(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error)
}

// RelayEpochs is what the executor uses of the RelayEpoch API;
// *kube.RelayEpochs is one.
type RelayEpochs interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayEpochList, error)
	UpdateStatus(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error)
}

// EndpointOwnerships is what the executor uses of the EndpointOwnership
// API; *kube.EO is one.
type EndpointOwnerships interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error)
	UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error)
}

var (
	_ Ctl                = (*binrpc.Client)(nil)
	_ ControlTerms       = (*kube.ControlTerms)(nil)
	_ SetAuthorities     = (*kube.SetAuthorities)(nil)
	_ RelayEpochs        = (*kube.RelayEpochs)(nil)
	_ EndpointOwnerships = (*kube.EO)(nil)
)

// Row is a row of Kamailio's set database, as rtpengine.show all lists it
// too: a set ID, the URL of the set's member, and whether that is
// disabled for good.
type Row struct {
	SetID    int32
	URL      string
	Disabled bool
}

// Database is Kamailio's set database, which only the executor writes.
// Put adds row, or sets Disabled in the row of its set ID and URL; Delete
// removes that row.
type Database interface {
	Rows(ctx context.Context) ([]Row, error)
	Put(ctx context.Context, row Row) error
	Delete(ctx context.Context, row Row) error
}

// Kube is the API the executor uses. Term names the ControlTerm of its
// Kamailio instance; Warn creates a Warning Event, Note a Normal one.
type Kube struct {
	Term               string
	ControlTerms       ControlTerms
	SetAuthorities     SetAuthorities
	RelayEpochs        RelayEpochs
	EndpointOwnerships EndpointOwnerships
	Warn               func(ctx context.Context, reason, message string) error
	Note               func(ctx context.Context, reason, message string) error
}
