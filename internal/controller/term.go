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
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// ControlTerms is what the controller uses of the ControlTerm API;
// *kube.ControlTerms is one.
type ControlTerms interface {
	Get(ctx context.Context, name string) (*v1alpha1.ControlTerm, error)
	Update(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error)
}

var _ ControlTerms = (*kube.ControlTerms)(nil)

// raiseTerm adds 1 to the term of ControlTerm name and returns the new
// term. A write that conflicts is tried again, with no bound, while the
// term is still the one read. Once the term changed it fails: raising
// another leader's term again would fence that leader out.
func raiseTerm(ctx context.Context, terms ControlTerms, name string) (int64, error) {
	ct, err := terms.Get(ctx, name)
	if err != nil {
		return 0, err
	}
	read := ct.Spec.Term
	for {
		ct.Spec.Term = read + 1
		_, err := terms.Update(ctx, ct)
		if err == nil {
			return read + 1, nil
		}
		if !apierrors.IsConflict(err) {
			return 0, err
		}
		// The executor's status writes change the resourceVersion too.
		if ct, err = terms.Get(ctx, name); err != nil {
			return 0, err
		}
		if ct.Spec.Term != read {
			return 0, termChanged(name, read, ct.Spec.Term)
		}
	}
}

// termChanged is the error of a leader that read term from and now reads
// to. Only a restore of the API takes the term down.
func termChanged(name string, from, to int64) error {
	if to < from {
		return fmt.Errorf("ControlTerm %s: the term went down from %d to %d", name, from, to)
	}
	return fmt.Errorf("ControlTerm %s: another leader raised the term from %d to %d", name, from, to)
}

// fencePoll is how often Fence reads the ControlTerm while it waits:
// voip-controller reads each term by name and does not watch them.
const fencePoll = time.Second

// Fence raises the term of ControlTerm name by 1 and returns the new term
// once the Kamailio executor acknowledges it in status.fenceAck. A leader
// writes SetAuthorities only after that: the executor refuses a term it
// has not committed to. Fence fails once the term changed.
func Fence(ctx context.Context, terms ControlTerms, name string, log *slog.Logger) (int64, error) {
	term, err := raiseTerm(ctx, terms, name)
	if err != nil {
		return 0, err
	}
	log.Info("waiting for the Kamailio executor's fence ACK", "controlTerm", name, "term", term)
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(fencePoll):
		}
		ct, err := terms.Get(ctx, name)
		switch {
		case err != nil:
			log.Warn("ControlTerm not read", "controlTerm", name, "err", err)
		case ct.Spec.Term != term:
			return 0, termChanged(name, term, ct.Spec.Term)
		case ct.Status.FenceAck.Term == term:
			log.Info("fenced", "controlTerm", name, "term", term)
			return term, nil
		}
	}
}
