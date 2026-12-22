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
	"net/http"
	"sync"
	"time"

	"k8s.io/client-go/tools/leaderelection"
)

// Health answers the kubelet's probes of voip-controller.
type Health struct {
	mu    sync.Mutex
	ready []func() bool
	lease *leaderelection.HealthzAdaptor
}

// NewHealth returns a Health with no readiness check. Its liveness check
// fails once a leader has not renewed its Lease for 20 s past the Lease's
// duration, kube-controller-manager's tolerance.
func NewHealth() *Health {
	return &Health{lease: leaderelection.NewLeaderHealthzAdaptor(20 * time.Second)}
}

// Ready adds a check that must pass for the controller to be ready. It
// must not block.
func (h *Health) Ready(check func() bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ready = append(h.ready, check)
}

// Handler serves GET /readyz, which fails until every readiness check
// passes, and GET /livez, which fails as NewHealth says.
func (h *Health) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, ready := range h.ready {
			if !ready() {
				http.Error(w, "not ready", http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) {
		if err := h.lease.Check(r); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}
