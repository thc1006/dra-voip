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

package plan

import (
	"context"
	"fmt"
	"slices"

	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Ownerships reads and writes EndpointOwnerships; *kube.EO is one.
type Ownerships interface {
	Records
	Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, error)
	Create(ctx context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error)
	Update(ctx context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error)
}

// Epochs lists RelayEpochs; *kube.RelayEpochs is one.
type Epochs interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayEpochList, error)
}

// kubeClient is the Client of a cluster. It keeps each record it reads, so
// that an update puts the whole object back.
type kubeClient struct {
	eo   Ownerships
	re   Epochs
	kc   kubernetes.Interface
	read map[string]*v1alpha1.EndpointOwnership
}

// NewClient returns the Client of the cluster that kc, eo and re reach.
func NewClient(kc kubernetes.Interface, eo Ownerships, re Epochs) Client {
	return &kubeClient{eo: eo, re: re, kc: kc, read: map[string]*v1alpha1.EndpointOwnership{}}
}

// kubeError maps the API errors the subcommands judge to Client's errors.
func kubeError(err error) error {
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	case apierrors.IsAlreadyExists(err):
		return fmt.Errorf("%w: %w", ErrExists, err)
	case apierrors.IsConflict(err):
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}

func (c *kubeClient) Get(ctx context.Context, name string) (*Record, error) {
	eo, err := c.eo.Get(ctx, name)
	if err != nil {
		return nil, kubeError(err)
	}
	c.read[name] = eo
	return recordOf(eo), nil
}

func (c *kubeClient) List(ctx context.Context) ([]*Record, error) {
	l, err := c.eo.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var rs []*Record
	for i := range l.Items {
		rs = append(rs, recordOf(&l.Items[i]))
	}
	return rs, nil
}

func recordOf(eo *v1alpha1.EndpointOwnership) *Record {
	s := eo.Spec
	r := &Record{Name: eo.Name, ResourceVersion: eo.ResourceVersion, Finalizers: eo.Finalizers,
		Realm: s.Realm, LocalIP: s.LocalIP, IPFamily: s.IPFamily, ConflictAck: s.ConflictAck,
		Conflicts: int64(len(eo.Status.Conflicts)), Blocks: slices.Clone(s.Blocks), RetiredClean: map[string]bool{}}
	for _, o := range s.Owners {
		r.Owners = append(r.Owners, Owner(o))
	}
	for i, x := range eo.Status.Conflicts {
		if int64(i) >= s.ConflictAck && x.Reason == endpoint.OlderOwner {
			r.OlderOwner = append(r.OlderOwner, x)
		}
	}
	for _, b := range eo.Status.RetiredBlocks {
		r.RetiredClean[b.Name] = b.Clean
	}
	return r
}

func (c *kubeClient) Create(ctx context.Context, r *Record) error {
	eo := &v1alpha1.EndpointOwnership{
		ObjectMeta: metav1.ObjectMeta{Name: r.Name, Finalizers: r.Finalizers},
		Spec: v1alpha1.EndpointOwnershipSpec{Realm: r.Realm, LocalIP: r.LocalIP, IPFamily: r.IPFamily,
			Blocks: []v1alpha1.BlockEntry{}, Owners: owners(r.Owners), ConflictAck: r.ConflictAck},
	}
	_, err := c.eo.Create(ctx, eo)
	return kubeError(err)
}

// Update puts the record as Get read it, with r's owners, conflictAck and
// blocks.
func (c *kubeClient) Update(ctx context.Context, r *Record) error {
	eo := c.read[r.Name]
	if eo == nil || eo.ResourceVersion != r.ResourceVersion {
		return fmt.Errorf("%s at resourceVersion %s was not read: %w", r.Name, r.ResourceVersion, ErrConflict)
	}
	eo = eo.DeepCopy()
	eo.Spec.Owners, eo.Spec.ConflictAck, eo.Spec.Blocks = owners(r.Owners), r.ConflictAck, r.Blocks
	_, err := c.eo.Update(ctx, eo)
	return kubeError(err)
}

func (c *kubeClient) SystemUUID(ctx context.Context, node string) (string, error) {
	n, err := c.kc.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return n.Status.NodeInfo.SystemUUID, nil
}

func (c *kubeClient) Reports(ctx context.Context, node, reason string) ([]string, error) {
	sel := fields.Set{"involvedObject.kind": "Node", "reason": reason, "source": "dra-voip-node"}
	if node != "" {
		sel["involvedObject.name"] = node
	}
	list, err := c.kc.CoreV1().Events(metav1.NamespaceDefault).List(ctx, metav1.ListOptions{FieldSelector: sel.String()})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range list.Items {
		out = append(out, e.Message)
	}
	return out, nil
}

func (c *kubeClient) Relays(ctx context.Context) ([]v1alpha1.RelayEpoch, error) {
	l, err := c.re.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return l.Items, nil
}

func (c *kubeClient) Claims(ctx context.Context, node string, blocks []string) (uids, pods []string, err error) {
	res, err := c.Relays(ctx)
	if err != nil {
		return nil, nil, err
	}
	var relays []string
	for _, e := range res {
		if e.Spec.Node == node && slices.Contains(blocks, e.Spec.Block) {
			uids = append(uids, e.Spec.ClaimUID)
			relays = append(relays, e.Spec.PodUID)
		}
	}
	cs, err := c.kc.ResourceV1().ResourceClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, err
	}
	for _, rc := range cs.Items {
		a := rc.Status.Allocation
		if a == nil || !slices.ContainsFunc(a.Devices.Results, func(r resourceapi.DeviceRequestAllocationResult) bool {
			return r.Driver == endpoint.DriverName && r.Pool == node && slices.Contains(blocks, r.Device)
		}) {
			continue
		}
		uids = append(uids, string(rc.UID))
		for _, p := range rc.Status.ReservedFor {
			if p.APIGroup == "" && p.Resource == "pods" {
				pods = append(pods, rc.Namespace+"/"+p.Name)
			}
		}
	}
	// A Failed or Succeeded Pod holds no reservation.
	ps, err := c.kc.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String()})
	if err != nil {
		return nil, nil, err
	}
	for _, p := range ps.Items {
		if slices.Contains(relays, string(p.UID)) {
			pods = append(pods, p.Namespace+"/"+p.Name)
		}
	}
	slices.Sort(uids)
	slices.Sort(pods)
	return slices.Compact(uids), slices.Compact(pods), nil
}

func owners(in []Owner) []v1alpha1.Owner {
	var vs []v1alpha1.Owner
	for _, o := range in {
		vs = append(vs, v1alpha1.Owner(o))
	}
	return vs
}
