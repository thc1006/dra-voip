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
	"fmt"
	"log/slog"
	"slices"

	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/kubelet"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// HolderReleases has the verbs the node uses on HolderRelease.
type HolderReleases interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.HolderReleaseList, error)
	UpdateStatus(ctx context.Context, hr *v1alpha1.HolderRelease) (*v1alpha1.HolderRelease, error)
}

// clearable are the states clear-holder clears a holder in (design L790).
var clearable = []string{"Prepared", "Cleaning", "Cooling"}

// AnswerHolderReleases answers each HolderRelease of n's node that has no
// result: Cleared once the holder is cleared, or Refused with the reason.
// One whose check may still pass, as after an incomplete socket scan, is
// left for the next round.
func (n *Node) AnswerHolderReleases(ctx context.Context, kube kubernetes.Interface) error {
	lctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	l, err := n.HolderReleases.List(lctx, metav1.ListOptions{})
	cancel()
	if err != nil {
		return fmt.Errorf("list HolderReleases: %w", err)
	}
	var errs []error
	for _, hr := range l.Items {
		if hr.Spec.Node != n.NodeName || hr.Status.Result != "" {
			continue
		}
		refusal, err := n.releaseHolder(ctx, kube, hr.Spec)
		if err != nil {
			errs = append(errs, fmt.Errorf("HolderRelease %s: %w", hr.Name, err))
			continue
		}
		hr.Status = v1alpha1.HolderReleaseStatus{Result: "Cleared"}
		if refusal != "" {
			hr.Status = v1alpha1.HolderReleaseStatus{Result: "Refused", Reason: refusal}
		}
		wctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
		_, err = n.HolderReleases.UpdateStatus(wctx, &hr)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("HolderRelease %s: %w", hr.Name, err))
			continue
		}
		slog.Info("answered HolderRelease", "holderRelease", hr.Name, "result", hr.Status.Result, "reason", refusal)
	}
	return errors.Join(errs...)
}

// releaseHolder clears the holder of s.Block once the checks of design
// L792 to L794 pass, and otherwise says why not. An error is one to try
// again. A hold it cleared before counts as cleared, in case the status
// was not written then, once the claim's files are gone too.
func (n *Node) releaseHolder(ctx context.Context, kube kubernetes.Interface, s v1alpha1.HolderReleaseSpec) (string, error) {
	var refusal string
	var cleared bool
	var b endpoint.Block
	err := n.Ledger.view(func(tx *ledgerTx) error {
		e, revoked, err := tx.tx.Claim(state.Revoked, s.ClaimUID)
		if err != nil {
			return err
		}
		r, _, err := tx.tx.Block(n.Record, s.Block)
		if err != nil {
			return err
		}
		cleared = revoked && e.Source == state.SourceClearHolder && e.Block == s.Block && r.ClaimUID != s.ClaimUID
		if refusal, err = n.holdRefusal(tx, s.Block, s.ClaimUID); err != nil || refusal != "" {
			return err
		}
		b, err = n.blockOf(tx.tx, s.Block)
		return err
	})
	switch {
	case err != nil:
		return "", err
	case cleared:
		// The revocation is stored, but a step after it may have failed.
		ctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(s.ClaimUID), locks.PerUIDWait)
		if err != nil {
			return "", fmt.Errorf("%w: per-UID lock of %s: %w", reconcile.ErrRetry, s.ClaimUID, err)
		}
		defer release()
		return "", n.dropGrant(ctx, s.ClaimUID, state.SourceClearHolder)
	case refusal != "":
		return refusal, nil
	}
	switch found, err := claimInAPI(ctx, kube, s.ClaimUID); {
	case apierrors.IsForbidden(err):
		return "dra-voip-node may not list the claims of every namespace", nil
	case err != nil:
		return "", fmt.Errorf("list claims: %w", err)
	case found:
		return "the claim is still in the API", nil
	}
	switch listed, err := kubelet.HasClaim(n.KubeletCheckpoint, s.ClaimUID); {
	case err != nil:
		return err.Error(), nil
	case listed:
		return "the kubelet's checkpoint lists the claim", nil
	}
	switch err := n.noSockets(ctx, b); {
	case errors.Is(err, reconcile.ErrRetry):
		return "", err
	case err != nil:
		return err.Error(), nil
	}
	return n.clearHolder(ctx, s.Block, s.ClaimUID)
}

// claimInAPI reports whether the API has claim uid, in any namespace,
// managed or not. It reads the claims in pages, each within TAPI.
func claimInAPI(ctx context.Context, kube kubernetes.Interface, uid string) (bool, error) {
	opts := metav1.ListOptions{Limit: 500}
	for {
		lctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
		l, err := kube.ResourceV1().ResourceClaims(metav1.NamespaceAll).List(lctx, opts)
		cancel()
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(l.Items, func(c resourceapi.ResourceClaim) bool { return string(c.UID) == uid }) {
			return true, nil
		}
		if l.Continue == "" {
			return false, nil
		}
		opts.Continue = l.Continue
	}
}

// holdRefusal says why clear-holder must not clear uid from block, or ""
// when uid holds block in a clearable state, or a grant of block to uid is
// open, which only uid's next Prepare would settle.
func (n *Node) holdRefusal(tx *ledgerTx, block, uid string) (string, error) {
	b, ok, err := tx.tx.Block(n.Record, block)
	if err != nil {
		return "", err
	}
	open, err := tx.Intents()
	switch {
	case err != nil:
		return "", err
	case !ok:
		return fmt.Sprintf("block %s is not on this node", block), nil
	case slices.ContainsFunc(open, func(in reconcile.Intent) bool {
		return in.Kind == reconcile.Grant && !in.Abandoned && in.Body.ClaimUID == uid && in.Body.Block == block
	}):
		return "", nil
	case b.ClaimUID != uid:
		return fmt.Sprintf("claim %s does not hold block %s", uid, block), nil
	case !slices.Contains(clearable, b.State):
		return fmt.Sprintf("block %s is %s, not Prepared, Cleaning or Cooling", block, b.State), nil
	}
	return "", nil
}

// clearHolder revokes uid and clears its hold on block, or its open
// grant, in Unprepare's order, under uid's per-UID lock. The revocation
// checks the hold in the same transaction, so a block that moved on since
// is refused, with why.
func (n *Node) clearHolder(ctx context.Context, block, uid string) (string, error) {
	ctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(uid), locks.PerUIDWait)
	if err != nil {
		return "", fmt.Errorf("%w: per-UID lock of %s: %w", reconcile.ErrRetry, uid, err)
	}
	defer release()
	var refusal string
	err = n.Ledger.update(ctx, func(tx *ledgerTx) (err error) {
		if refusal, err = n.holdRefusal(tx, block, uid); err != nil || refusal != "" {
			return err
		}
		return n.revokeIn(tx, uid, state.SourceClearHolder)
	})
	if err != nil {
		return "", fmt.Errorf("%w: revocation of %s: %w", reconcile.ErrRetry, uid, err)
	}
	if refusal != "" {
		return refusal, nil
	}
	return "", n.dropGrant(ctx, uid, state.SourceClearHolder)
}
