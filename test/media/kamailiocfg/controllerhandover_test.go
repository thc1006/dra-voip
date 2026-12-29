//go:build g0a && linux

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

package kamailiocfg_test

import (
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/kube"
)

// TestControllerHandover runs a voip-controller process against
// kube-apiserver with the chart's RBAC and policies. It leads and raises the
// ControlTerm's term.
func TestControllerHandover(t *testing.T) {
	t.Parallel()
	c := startCluster(t, newNGBackend(t, false).addr)
	terms, err := kube.NewControlTerms(&rest.Config{Host: c.URL})
	if err != nil {
		t.Fatal(err)
	}
	c.controller(t, "voip-controller-1")
	if !eventuallyWithin(30*time.Second, func() bool {
		ct, err := terms.Get(t.Context(), "kamailio-0")
		return err == nil && ct.Spec.Term == 1
	}) {
		t.Error("voip-controller-1 did not raise the term to 1 in 30 s")
	}
}
