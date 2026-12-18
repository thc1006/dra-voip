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
	"context"
	"errors"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// External is the reconciler's view of an API server's EndpointOwnerships.
type External struct{ eo *kube.EO }

// NewExternal returns the EndpointOwnerships of cfg's API server.
func NewExternal(cfg *rest.Config) (*External, error) {
	c := rest.CopyConfig(cfg)
	c.Wrap(func(rt http.RoundTripper) http.RoundTripper { return dated{rt} })
	// The kubelet's own limits: at client-go's 5 QPS, a CAS waited for
	// the other requests of four relays that started at once.
	c.QPS, c.Burst = 50, 100
	eo, err := kube.NewEO(c)
	return &External{eo}, err
}

// dateKey carries where a request's context wants the response's Date.
type dateKey struct{}

type dated struct{ http.RoundTripper }

func (d dated) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := d.RoundTripper.RoundTrip(r)
	if p, ok := r.Context().Value(dateKey{}).(*time.Time); ok && err == nil {
		*p, _ = http.ParseTime(resp.Header.Get("Date"))
	}
	return resp, err
}

// Get reads the record name and the Date of the API server's answer.
func (x *External) Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, time.Time, error) {
	locks.NoAPI(ctx)
	var date time.Time
	eo, err := x.eo.Get(context.WithValue(ctx, dateKey{}, &date), name)
	if err == nil && date.IsZero() {
		err = errors.New("the API server's answer has no Date")
	}
	return eo, date, err
}

// UpdateStatus writes eo's status if the record is still at rv.
func (x *External) UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership, rv string) (*v1alpha1.EndpointOwnership, error) {
	locks.NoAPI(ctx)
	eo = eo.DeepCopy()
	eo.ResourceVersion = rv
	return x.eo.UpdateStatus(ctx, eo)
}

// Watch sends the record name, or every record if name is empty, each
// time it changes after rv, until ctx ends or the API server ends the
// watch. An empty rv first sends the records as they are.
func (x *External) Watch(ctx context.Context, name, rv string) (<-chan *v1alpha1.EndpointOwnership, error) {
	locks.NoAPI(ctx)
	opts := metav1.ListOptions{ResourceVersion: rv}
	if name != "" {
		opts.FieldSelector = fields.OneTermEqualSelector("metadata.name", name).String()
	}
	w, err := x.eo.Watch(ctx, opts)
	if err != nil {
		return nil, err
	}
	ch := make(chan *v1alpha1.EndpointOwnership)
	go func() {
		defer close(ch)
		defer w.Stop()
		for ev := range w.ResultChan() {
			eo, ok := ev.Object.(*v1alpha1.EndpointOwnership)
			if !ok {
				continue
			}
			select {
			case ch <- eo:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// List reads every record.
func (x *External) List(ctx context.Context) ([]v1alpha1.EndpointOwnership, error) {
	locks.NoAPI(ctx)
	l, err := x.eo.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return l.Items, nil
}
