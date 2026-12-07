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
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const eoResource = "endpointownerships"

// newClient returns a client of dra.voip/v1alpha1 and the codec of its
// query parameters. Its scheme knows only that version.
func newClient(cfg *rest.Config) (rest.Interface, runtime.ParameterCodec, error) {
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		return nil, nil, err
	}
	c := rest.CopyConfig(cfg)
	c.GroupVersion = &v1alpha1.SchemeGroupVersion
	c.APIPath = "/apis"
	c.NegotiatedSerializer = serializer.NewCodecFactory(s).WithoutConversion()
	if c.UserAgent == "" {
		c.UserAgent = rest.DefaultKubernetesUserAgent()
	}
	rc, err := rest.RESTClientFor(c)
	return rc, runtime.NewParameterCodec(s), err
}

// do sends r and decodes the answer into out.
func do[T runtime.Object](ctx context.Context, r *rest.Request, out T) (T, error) {
	return out, r.Do(ctx).Into(out)
}

// EO reads and writes EndpointOwnership records. Update and UpdateStatus
// put the whole object and are conditional on its resourceVersion. Errors
// come back unchanged for apierrors.IsNotFound, IsAlreadyExists and
// IsConflict.
type EO struct {
	c  rest.Interface
	pc runtime.ParameterCodec
}

// NewEO returns a client of EndpointOwnership records.
func NewEO(cfg *rest.Config) (*EO, error) {
	c, pc, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	return &EO{c, pc}, nil
}

// Get reads the record name.
func (e *EO) Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, error) {
	return do(ctx, e.c.Get().Resource(eoResource).Name(name), &v1alpha1.EndpointOwnership{})
}

// Create creates eo.
func (e *EO) Create(ctx context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	return do(ctx, e.c.Post().Resource(eoResource).Body(eo), &v1alpha1.EndpointOwnership{})
}

// Update puts eo, without its status.
func (e *EO) Update(ctx context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	return do(ctx, e.c.Put().Resource(eoResource).Name(eo.Name).Body(eo), &v1alpha1.EndpointOwnership{})
}

// UpdateStatus puts the status of eo.
func (e *EO) UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	return do(ctx, e.c.Put().Resource(eoResource).Name(eo.Name).SubResource("status").Body(eo), &v1alpha1.EndpointOwnership{})
}

// List lists the records.
func (e *EO) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return do(ctx, e.c.Get().Resource(eoResource).VersionedParams(&opts, e.pc), &v1alpha1.EndpointOwnershipList{})
}

// Watch watches the records, as an informer's ListWatch does.
func (e *EO) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	opts.Watch = true
	return e.c.Get().Resource(eoResource).VersionedParams(&opts, e.pc).Watch(ctx)
}
