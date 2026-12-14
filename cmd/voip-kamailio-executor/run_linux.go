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

package main

import (
	"context"
	"log/slog"
	"os"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/kube"
)

// clients are what the executor uses of the cluster: watch is the watch of
// the EndpointOwnerships that voip-controller uses too.
type clients struct {
	records executor.EndpointOwnerships
	terms   executor.ControlTerms
	sets    executor.SetAuthorities
	epochs  executor.RelayEpochs
	events  typedcorev1.EventsGetter
	watch   controller.Client
}

// newClient connects to the cluster; a seam for tests.
var newClient = func(kubeconfig string) (*clients, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	eo, err := kube.NewEO(cfg)
	if err != nil {
		return nil, err
	}
	terms, err := kube.NewControlTerms(cfg)
	if err != nil {
		return nil, err
	}
	sets, err := kube.NewSetAuthorities(cfg)
	if err != nil {
		return nil, err
	}
	epochs, err := kube.NewRelayEpochs(cfg)
	if err != nil {
		return nil, err
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	w, err := controller.NewKube(eo, kc.CoreV1(), os.Getenv("POD_NAMESPACE"), os.Getenv("POD_NAME"))
	return &clients{records: eo, terms: terms, sets: sets, epochs: epochs, events: kc.CoreV1(), watch: w}, err
}

// runExecutor runs the executor of c until ctx ends, with Events about
// its own Pod.
func runExecutor(ctx context.Context, c config, log *slog.Logger) error {
	cl, err := newClient(c.kubeconfig)
	if err != nil {
		return err
	}
	pod := corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: os.Getenv("POD_NAMESPACE"), Name: os.Getenv("POD_NAME")}
	k := executor.Kube{Term: c.controlTerm, ControlTerms: cl.terms, SetAuthorities: cl.sets, RelayEpochs: cl.epochs, EndpointOwnerships: cl.records,
		Warn: event(cl.events, pod, corev1.EventTypeWarning), Note: event(cl.events, pod, corev1.EventTypeNormal)}
	e, err := executor.Open(c.dir, &binrpc.Socket{Path: c.ctl}, executor.Postgres{URL: c.database}, k)
	if err != nil {
		return err
	}
	defer func() { _ = e.Close() }()
	records, err := cl.watch.Watch(ctx)
	if err != nil {
		return err
	}
	return e.Run(ctx, records, log)
}

// event returns a function that records an Event of type typ about pod.
// controller.Kube's Warn names voip-controller, and records no Normal one.
func event(events typedcorev1.EventsGetter, pod corev1.ObjectReference, typ string) func(ctx context.Context, reason, message string) error {
	return func(ctx context.Context, reason, message string) error {
		now := metav1.Now()
		ev := &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{GenerateName: pod.Name + ".", Namespace: pod.Namespace},
			InvolvedObject: pod, Reason: reason, Message: message, Type: typ,
			Source: corev1.EventSource{Component: "voip-kamailio-executor"}, FirstTimestamp: now, LastTimestamp: now, Count: 1,
		}
		_, err := events.Events(pod.Namespace).Create(ctx, ev, metav1.CreateOptions{})
		return err
	}
}
