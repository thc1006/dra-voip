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
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Fence commits the executor to its ControlTerm's term when that is newer,
// first in the record, then in the ControlTerm's fenceAck with Kamailio's
// lifecycle token. It writes a fenceAck of an older term again, as a crash
// leaves it after the record. It refuses a term older than the committed
// one. Fence and Apply run on one goroutine, so that no apply of an older
// term writes Kamailio after the fenceAck.
func (e *Executor) Fence(ctx context.Context) error {
	r, err := e.record(ctx)
	if err != nil {
		return err
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	switch {
	case ct.Spec.Term < r.Term:
		return fmt.Errorf("refused term %d: older than the committed %d", ct.Spec.Term, r.Term)
	case ct.Spec.Term > r.Term:
		r.Term = ct.Spec.Term
		if err := e.Save(r); err != nil {
			return err
		}
	case ct.Status.FenceAck.Term >= r.Term:
		return nil
	}
	ct.Status.FenceAck = v1alpha1.FenceAck{Term: r.Term, Incarnation: r.Incarnation, Time: time.Now().UTC().Format(time.RFC3339)}
	_, err = e.kube.ControlTerms.UpdateStatus(ctx, ct)
	return err
}
