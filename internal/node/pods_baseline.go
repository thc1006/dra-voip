//go:build linux && dravoip_baseline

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
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// gated is true for a Pod that waits for its grant only.
func gated(p *corev1.Pod) bool {
	g := p.Spec.SchedulingGates
	return p.DeletionTimestamp == nil && len(g) == 1 && g[0].Name == endpoint.GrantGate
}

// admitPod grants the gated Pod p the block it asks for, as Prepare does a
// claim, and then lets it be scheduled. The grant's UUID stands for the
// claim's UID.
func (n *Node) admitPod(ctx context.Context, kube kubernetes.Interface, p *corev1.Pod) error {
	start := time.Now()
	err := n.preparePod(ctx, p)
	observePrepare(start, err)
	result := map[string]any{"claim": p.Annotations[endpoint.GrantAnnotation], "pod": p.UID}
	if err != nil {
		result["error"], result["retry"] = err.Error(), errors.Is(err, reconcile.ErrRetry)
	}
	_ = n.Events.Record("prepare-result", result)
	if err != nil {
		return err
	}
	// The gates may have changed since p was read.
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": p.UID},
		{"op": "test", "path": "/spec/schedulingGates", "value": p.Spec.SchedulingGates},
		{"op": "remove", "path": "/spec/schedulingGates/0"},
	})
	if err != nil {
		return err
	}
	_, err = kube.CoreV1().Pods(p.Namespace).Patch(ctx, p.Name, types.JSONPatchType, patch, metav1.PatchOptions{})
	return err
}

// preparePod is Prepare for the Pod p: once it returns nil, p holds its
// block, and its files and socket are there.
func (n *Node) preparePod(ctx context.Context, p *corev1.Pod) error {
	uid, block := p.Annotations[endpoint.GrantAnnotation], p.Annotations[endpoint.BlockAnnotation]
	if err := n.checkPod(p); err != nil {
		return err
	}
	done, err := n.replayOrIsolate(ctx, uid, block)
	if err != nil {
		return err
	}
	if !done {
		if err := n.unused(ctx, uid); err != nil {
			return err
		}
		if err := n.grant(ctx, reconcile.Body{Block: block, ToState: "Prepared", ClaimUID: uid, PodUID: string(p.UID)}); err != nil {
			return err
		}
	}
	isolated, err := n.isolateStale(ctx)
	if err != nil {
		return err
	}
	if isolated {
		return fmt.Errorf("grant %s: block %s is Quarantined", uid, block)
	}
	if err := n.serve(uid); err != nil {
		return fmt.Errorf("%w: socket of %s: %w", reconcile.ErrRetry, uid, err)
	}
	return nil
}

// checkPod fails unless p is a relay Pod for this node whose host paths
// are the two directories of its own grant, the configuration read-only,
// and no other Pod has that grant.
func (n *Node) checkPod(p *corev1.Pod) error {
	uid := p.Annotations[endpoint.GrantAnnotation]
	if err := files.ValidUID(uid); err != nil {
		return err
	}
	if !slices.Contains(n.Namespaces, p.Namespace) {
		return fmt.Errorf("grant %s: namespace %q is not managed", uid, p.Namespace)
	}
	if node := p.Labels[endpoint.NodeLabel]; node != n.NodeName {
		return fmt.Errorf("grant %s is for node %q", uid, node)
	}
	config, journal := filepath.Join(files.ClaimsDir, uid), filepath.Join(files.JournalDir, uid)
	var paths []string
	for _, v := range p.Spec.Volumes {
		if v.HostPath == nil {
			continue
		}
		paths = append(paths, v.HostPath.Path)
		for _, c := range slices.Concat(p.Spec.InitContainers, p.Spec.Containers) {
			for _, m := range c.VolumeMounts {
				if m.Name == v.Name && v.HostPath.Path == config && !m.ReadOnly {
					return fmt.Errorf("grant %s: container %s mounts the configuration writable", uid, c.Name)
				}
			}
		}
	}
	if slices.Sort(paths); !slices.Equal(paths, []string{config, journal}) {
		return fmt.Errorf("grant %s: host paths %q, want its two directories", uid, paths)
	}
	holders, err := n.holders()
	if err != nil {
		return err
	}
	if pod, ok := holders[uid]; ok && pod != string(p.UID) {
		return fmt.Errorf("grant %s is of Pod %s", uid, pod)
	}
	return nil
}

// holders returns the Pod UID of each grant that holds a block or whose
// intent is open.
func (n *Node) holders() (map[string]string, error) {
	pods := map[string]string{}
	err := n.Ledger.view(func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		open, err := tx.Intents()
		for _, in := range open {
			if in.Kind == reconcile.Grant && !in.Abandoned {
				pods[in.Body.ClaimUID] = in.Body.PodUID
			}
		}
		for _, b := range blocks {
			if b.ClaimUID != "" {
				pods[b.ClaimUID] = b.PodUID
			}
		}
		return err
	})
	return pods, err
}
