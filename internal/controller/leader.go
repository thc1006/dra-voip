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
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordinationv1 "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// leaseName names the Lease of voip-controller's leader, in its own
// namespace.
const leaseName = "voip-controller"

// LeadConfig configures Lead. Identity names this process in the Lease;
// Term names the ControlTerm of the Kamailio instance. Health, from
// NewHealth, is required: it is ready once this process has fenced the
// executor, and checks its Lease.
type LeadConfig struct {
	Leases              coordinationv1.LeasesGetter
	Namespace, Identity string
	Terms               ControlTerms
	Term                string
	Log                 *slog.Logger
	Health              *Health
}

// Lead waits until this process holds the Lease, fences the executor to a
// new term and runs leading with that term, under a context that ends
// when the process stops leading. It returns after leading, with an error
// if the Lease was lost: a process leads only once, so that each time
// leadership changes the term is raised.
func Lead(ctx context.Context, cfg LeadConfig, leading func(ctx context.Context, term int64) error) error {
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	elected := make(chan context.Context, 1)
	var fenced atomic.Bool
	cfg.Health.Ready(fenced.Load)
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Namespace: cfg.Namespace, Name: leaseName},
			Client:     cfg.Leases,
			LockConfig: resourcelock.ResourceLockConfig{Identity: cfg.Identity},
		},
		// kube-controller-manager's values.
		LeaseDuration: 15 * time.Second,
		RenewDeadline: 10 * time.Second,
		RetryPeriod:   2 * time.Second,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) { elected <- ctx },
			OnStoppedLeading: func() {},
		},
		Name: leaseName,
	})
	if err != nil {
		return err
	}
	cfg.Health.lease.SetLeaderElection(le)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		le.Run(runCtx)
	}()
	lost := fmt.Errorf("lost the Lease %s/%s", cfg.Namespace, leaseName)
	select {
	case <-stopped:
		// Run also ends when the Lease is lost before leading began here.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return lost
	case leadCtx := <-elected:
		cfg.Log.Info("leading", "lease", cfg.Namespace+"/"+leaseName, "identity", cfg.Identity)
		term, err := Fence(leadCtx, cfg.Terms, cfg.Term, cfg.Log)
		if err == nil {
			fenced.Store(true)
			err = leading(leadCtx, term)
		}
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case leadCtx.Err() != nil:
			err = lost
		}
		stop()
		<-stopped
		return err
	}
}
