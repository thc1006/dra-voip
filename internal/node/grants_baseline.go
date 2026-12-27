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
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	coreinformers "k8s.io/client-go/informers/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// watchGrants syncs n with the relay Pods for its node on every change of
// one and every period, until ctx ends. It returns a wait for that to stop.
func (n *Node) watchGrants(ctx context.Context, kube kubernetes.Interface) (func(), error) {
	wake := make(chan struct{}, 1)
	changed := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	h := cache.ResourceEventHandlerFuncs{AddFunc: func(any) { changed() }, UpdateFunc: func(_, _ any) { changed() }, DeleteFunc: func(any) { changed() }}
	mine := func(o *metav1.ListOptions) {
		o.LabelSelector = labels.Set{endpoint.NodeLabel: n.NodeName}.String()
	}
	var wg sync.WaitGroup
	var infs []cache.SharedIndexInformer
	var stores []cache.Store
	var synced []cache.InformerSynced
	for _, ns := range n.Namespaces {
		inf := coreinformers.NewFilteredPodInformer(kube, ns, 0, cache.Indexers{}, mine)
		if _, err := inf.AddEventHandler(h); err != nil {
			return nil, err
		}
		stores, synced = append(stores, inf.GetStore()), append(synced, inf.HasSynced)
		infs = append(infs, inf)
	}
	for _, inf := range infs {
		wg.Go(func() { inf.RunWithContext(ctx) })
	}
	wg.Go(func() {
		if !cache.WaitForCacheSync(ctx.Done(), synced...) {
			return
		}
		t := time.NewTicker(period)
		defer t.Stop()
		for {
			var pods []*corev1.Pod
			for _, s := range stores {
				for _, p := range s.List() {
					pods = append(pods, p.(*corev1.Pod))
				}
			}
			if err := n.syncPods(ctx, kube, pods); err != nil {
				slog.Warn("relay Pods not synced", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-t.C:
			}
		}
	})
	return wg.Wait, nil
}

// syncPods releases each grant whose Pod has ended or is gone, as the
// kubelet does a claim with Unprepare, and then admits the gated Pods of
// pods.
func (n *Node) syncPods(ctx context.Context, kube kubernetes.Interface, pods []*corev1.Pod) error {
	holders, err := n.holders()
	if err != nil {
		return err
	}
	var errs []error
	if len(over(holders, pods)) > 0 {
		// The informers may be behind: only the API server shows that a
		// Pod is gone.
		var live []*corev1.Pod
		for _, ns := range n.Namespaces {
			l, err := kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
			if err != nil {
				return err
			}
			for i := range l.Items {
				live = append(live, &l.Items[i])
			}
		}
		for _, uid := range over(holders, live) {
			err := n.unprepare(ctx, uid)
			result := map[string]any{"claim": uid, "pod": holders[uid]}
			if err != nil {
				result["error"] = err.Error()
				errs = append(errs, fmt.Errorf("release of grant %s: %w", uid, err))
			}
			_ = n.Events.Record("unprepare-result", result)
		}
	}
	for _, p := range pods {
		if !gated(p) {
			continue
		}
		if err := n.admitPod(ctx, kube, p); err != nil {
			errs = append(errs, fmt.Errorf("relay Pod %s/%s: %w", p.Namespace, p.Name, err))
		}
	}
	return errors.Join(errs...)
}

// over returns the grants of holders whose Pod has ended or is not in pods.
func over(holders map[string]string, pods []*corev1.Pod) []string {
	runs := map[string]bool{}
	for _, p := range pods {
		runs[string(p.UID)] = p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(holders)), func(uid string) bool { return runs[holders[uid]] })
}
