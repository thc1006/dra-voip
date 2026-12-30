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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/nftcount"
)

const (
	accessEvery  = time.Minute // between two reads of the access rules
	accessRemind = time.Hour   // between two Events about the same missing rules
)

// accessReport is what the last read of the access rules found.
type accessReport struct {
	read, sent int64  // CLOCK_BOOTTIME, 0 for never
	missing    string // the counters that sent named
}

// reportAccess counts the counters of the access rules that no rule of the
// node's table uses, and names them in a log line and an Event. One batch
// loads the rules of every block, so a block's gate counter stands for its
// backend port too. A relay still starts without them.
func (n *Node) reportAccess(ctx context.Context) error {
	now := n.Boottime()
	if n.Access == nil || n.access.read != 0 && time.Duration(now-n.access.read) < accessEvery {
		return nil
	}
	var counters []string
	err := n.Ledger.view(func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		for _, b := range blocks {
			if b.State != "Retired" {
				counters = append(counters, nftcount.GateCounter(b.Name))
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	// Without a block in use the node needs no rules.
	if counters != nil {
		counters = append(counters, nftcount.BackendRelay, nftcount.BackendSyn, nftcount.BackendListener)
	}
	var missing []string
	for _, c := range counters {
		switch err := n.Access(ctx, c); {
		case errors.Is(err, nftcount.ErrNotFound) || errors.Is(err, nftcount.ErrUnreferenced):
			missing = append(missing, c)
		case err != nil:
			return fmt.Errorf("counter %s of the access rules: %w", c, err)
		}
	}
	n.access.read = now
	metrics.MissingAccessRules.Set(float64(len(missing)))
	names := strings.Join(missing, ", ")
	if names != n.access.missing {
		n.kubeEvents.Drop("AccessRulesMissing", n.access.missing)
	}
	if names == "" || names == n.access.missing && time.Duration(now-n.access.sent) < accessRemind {
		n.access.missing = names
		return nil
	}
	slog.Warn("access rules missing", "table", nftcount.Table, "counters", names)
	// A later round sends a failed Event again.
	n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "AccessRulesMissing", names,
		fmt.Sprintf("table inet %s has no rule with the counters %s: load the access rules that nftrules -access prints", nftcount.Table, names))
	n.access.missing, n.access.sent = names, now
	return nil
}
