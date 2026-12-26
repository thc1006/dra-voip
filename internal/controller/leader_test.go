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

package controller

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Lead raises the term only once this process holds the Lease, and runs
// leading, where a leader writes SetAuthorities, only once the executor
// acknowledged that term.
func TestLead(t *testing.T) {
	for _, c := range []struct {
		name      string
		held      bool // by another process, from the start
		before    func(*v1alpha1.ControlTerm)
		onGet     func(int, *v1alpha1.ControlTerm) error
		lose      bool // the Lease's renewals fail once this process leads
		loseEarly bool // they fail from the first read of the ControlTerm on, before the ACK
		timeout   time.Duration
		err       string
		led       []int64
		writes    int
	}{
		{name: "leads", onGet: ackAt(3), timeout: time.Minute, err: "done", led: []int64{5}, writes: 1},
		{name: "Lease held", held: true, timeout: 10 * time.Second, err: context.DeadlineExceeded.Error()},
		{name: "never acknowledged", timeout: time.Minute, err: context.DeadlineExceeded.Error(), writes: 1},
		{name: "stale", before: func(ct *v1alpha1.ControlTerm) {
			change(ct, func(c *v1alpha1.ControlTerm) { c.Spec.Term = 5 })
		}, timeout: time.Minute, err: "another leader raised the term from 4 to 5"},
		{name: "Lease lost", onGet: ackAt(3), lose: true, timeout: time.Minute,
			err: "lost the Lease dra-voip-system/voip-controller", led: []int64{5}, writes: 1},
		// The ACK comes only after the Lease is lost, and no work runs.
		{name: "Lease lost before the ACK", onGet: ackAt(20), loseEarly: true, timeout: time.Minute,
			err: "lost the Lease dra-voip-system/voip-controller", writes: 1},
		{name: "no ControlTerm yet", onGet: createdAt(3), timeout: time.Minute, err: "done", led: []int64{5}, writes: 1},
		// Created only after the Lease is lost: the next leader raises the term.
		{name: "Lease lost before the ControlTerm", onGet: createdAt(20), loseEarly: true, timeout: time.Minute,
			err: "lost the Lease dra-voip-system/voip-controller"},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), c.timeout)
			defer cancel()
			kc := fake.NewClientset()
			leases := kc.CoordinationV1().Leases("dra-voip-system")
			if c.held {
				now := metav1.NewMicroTime(time.Now())
				held := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "voip-controller", Namespace: "dra-voip-system"},
					Spec: coordinationv1.LeaseSpec{HolderIdentity: new("voip-controller-b"), LeaseDurationSeconds: new(int32(15)),
						AcquireTime: &now, RenewTime: &now}}
				if _, err := leases.Create(ctx, held, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			var unavailable atomic.Bool
			kc.PrependReactor("update", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
				return unavailable.Load(), nil, errors.New("unavailable")
			})
			f := newFakeTerms(4)
			f.before = c.before
			f.onGet = func(i int, ct *v1alpha1.ControlTerm) error {
				if c.loseEarly {
					unavailable.Store(true)
				}
				if c.onGet == nil {
					return nil
				}
				return c.onGet(i, ct)
			}
			var led []int64
			cfg := LeadConfig{Leases: kc.CoordinationV1(), Namespace: "dra-voip-system", Identity: "voip-controller-a",
				Terms: f, Term: "kamailio-0", Log: quiet, Health: NewHealth()}
			err := Lead(ctx, cfg, func(ctx context.Context, term int64) error {
				led = append(led, term)
				if !c.lose {
					return errors.New("done")
				}
				unavailable.Store(true)
				<-ctx.Done()
				return ctx.Err()
			})
			if err == nil || !strings.Contains(err.Error(), c.err) || !slices.Equal(led, c.led) || len(f.writes) != c.writes {
				t.Errorf("%s: Lead = %v, led %v, term writes %v; want %q, led %v, %d writes", c.name, err, led, f.writes, c.err, c.led, c.writes)
			}
			// Ready once fenced, as work that ran shows.
			want := http.StatusServiceUnavailable
			if len(c.led) > 0 {
				want = http.StatusOK
			}
			if got := probe(cfg.Health, "/readyz"); got != want {
				t.Errorf("%s: /readyz %d after Lead, want %d", c.name, got, want)
			}
		})
	}
}

// A leader whose Lease renewal hangs fails /livez once 35 s, the Lease's
// duration and NewHealth's tolerance, have passed since its last renewal.
func TestLeadLiveness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		kc := fake.NewClientset()
		var hung atomic.Bool
		hang := make(chan struct{})
		kc.PrependReactor("update", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
			if hung.Load() {
				<-hang
			}
			return false, nil, nil
		})
		f := newFakeTerms(4)
		f.onGet = ackAt(3)
		cfg := LeadConfig{Leases: kc.CoordinationV1(), Namespace: "dra-voip-system", Identity: "voip-controller-a",
			Terms: f, Term: "kamailio-0", Log: quiet, Health: NewHealth()}
		var got []int
		_ = Lead(ctx, cfg, func(ctx context.Context, _ int64) error {
			got = append(got, probe(cfg.Health, "/livez"))
			// The last renewal was at most 2 s, the retry period, ago.
			hung.Store(true)
			time.Sleep(33 * time.Second)
			got = append(got, probe(cfg.Health, "/livez"))
			time.Sleep(5 * time.Second)
			got = append(got, probe(cfg.Health, "/livez"))
			close(hang)
			cancel()
			return nil
		})
		if want := []int{200, 200, 503}; !slices.Equal(got, want) {
			t.Errorf("/livez %v, want %v", got, want)
		}
	})
}
