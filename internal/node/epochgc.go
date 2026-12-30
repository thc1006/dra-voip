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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// CollectEpochs deletes this node's RelayEpochs of a block's earlier
// claims once the block is granted again (design L460), with one list
// per grant.
func (n *Node) CollectEpochs(ctx context.Context) error {
	var due []state.NamedBlock
	err := n.Ledger.view(func(tx *ledgerTx) error {
		all, err := tx.tx.Blocks(n.Record)
		for _, b := range all {
			if b.ClaimUID != "" && n.swept[b.Name] != b.ClaimUID {
				due = append(due, b)
			}
		}
		return err
	})
	if err != nil || len(due) == 0 {
		return err
	}
	lctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	list, err := n.RelayEpochs.List(lctx, metav1.ListOptions{})
	cancel()
	if err != nil {
		return err
	}
	if n.swept == nil {
		n.swept = map[string]string{}
	}
	var errs []error
	for _, b := range due {
		failed := len(errs)
		for _, re := range list.Items {
			if s := re.Spec; s.Node != n.NodeName || s.Block != b.Name || s.ClaimUID == b.ClaimUID {
				continue
			}
			dctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
			err := n.RelayEpochs.Delete(dctx, re.Name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(re.UID))})
			cancel()
			if err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
		if len(errs) == failed {
			n.swept[b.Name] = b.ClaimUID
		}
	}
	return errors.Join(errs...)
}
