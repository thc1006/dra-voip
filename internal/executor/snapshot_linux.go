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
	"errors"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// snapshotEvery is how often Snapshot counts the dialogs.
const snapshotEvery = 10 * time.Second

// Snapshot writes to each RelayEpoch whose relay may have calls the number
// of its dialogs, all from one read of Kamailio every snapshotEvery. Between
// two reads it returns the error of the last.
func (e *Executor) Snapshot(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if time.Since(e.snapped) >= snapshotEvery {
		e.snapped, e.snapErr = time.Now(), e.snapshot(ctx)
	}
	return e.snapErr
}

func (e *Executor) snapshot(ctx context.Context) error {
	l, err := e.kube.RelayEpochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	epochs := slices.DeleteFunc(l.Items, func(re v1alpha1.RelayEpoch) bool {
		k, phase := re.Status.Kamailio, re.Status.Node.Phase
		return !k.Registered && !k.Candidate || phase == "Ended" || phase == "Quarantined"
	})
	if len(epochs) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	counts, _, err := e.walk(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, re := range epochs {
		k := &re.Status.Kamailio
		k.SnapshotTime, k.Dialogs = now, 0
		if c := counts[tuple{re.Spec.SetID, re.Spec.ClaimUID, re.Spec.Epoch}]; c != nil {
			k.Dialogs = c.Dialogs
		}
		// The node wrote its status meanwhile: the next snapshot has the count.
		if _, err := e.kube.RelayEpochs.UpdateStatus(ctx, &re); err != nil && !apierrors.IsConflict(err) {
			errs = append(errs, fmt.Errorf("snapshot of RelayEpoch %s: %w", re.Name, err))
		}
	}
	return errors.Join(errs...)
}
