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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/reconcile"
)

// clients are what the executor uses of the cluster: watch watches the
// EndpointOwnerships with voip-controller's code, and pod is the
// executor's own Pod.
type clients struct {
	records executor.EndpointOwnerships
	terms   executor.ControlTerms
	sets    executor.SetAuthorities
	epochs  executor.RelayEpochs
	events  typedcorev1.EventsGetter
	watch   controller.Client
	pod     corev1.ObjectReference
}

// newClient connects to the cluster; a seam for tests.
var newClient = func(kubeconfig string, log *slog.Logger) (*clients, error) {
	ns, name := os.Getenv("POD_NAMESPACE"), os.Getenv("POD_NAME")
	if ns == "" || name == "" {
		return nil, errors.New("POD_NAMESPACE and POD_NAME must name the executor's Pod")
	}
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	// The clock that writes the witnesses of source kamailio.
	clock := &kube.Clock{Margin: reconcile.ClockMargin, Set: metrics.ExecutorClockOffsetSeconds.Set, Log: log}
	clock.Watch(cfg)
	// voip-controller's limits: at 5 QPS a reopen after a Kamailio
	// restart waits for the Get and the status write of each set.
	cfg.QPS, cfg.Burst = 50, 100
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
	w, err := controller.NewKube(eo, kc.CoreV1(), ns, name)
	pod := corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: ns, Name: name}
	return &clients{records: eo, terms: terms, sets: sets, epochs: epochs, events: kc.CoreV1(), watch: w, pod: pod}, err
}

// executorKube returns the API of the executor of c, with Events about
// its own Pod.
func executorKube(c config, cl *clients) executor.Kube {
	ev := kube.Events{Client: cl.events, Object: cl.pod, Component: "voip-kamailio-executor"}
	return executor.Kube{Term: c.controlTerm, ControlTerms: cl.terms, SetAuthorities: cl.sets, RelayEpochs: cl.epochs,
		EndpointOwnerships: cl.records, Warn: ev.Warn, Note: ev.Note}
}

// openExecutor is executor.Open; tests replace it.
var openExecutor = executor.Open

// runExecutor runs the executor of c until ctx ends.
func runExecutor(ctx context.Context, c config, log *slog.Logger) error {
	cl, err := newClient(c.kubeconfig, log)
	if err != nil {
		return err
	}
	e, err := openExecutor(c.dir, newCtl(c), &executor.Postgres{URL: c.database}, executorKube(c, cl))
	if err != nil {
		return err
	}
	defer func() { _ = e.Close() }()
	e.UAList = c.uaList
	records, err := cl.watch.Watch(ctx)
	if err != nil {
		return err
	}
	return e.Run(ctx, records, log)
}

// newCtl returns the client of c's ctl socket, which marks c.ready when
// it names a file.
func newCtl(c config) executor.Ctl {
	var ctl executor.Ctl = &binrpc.Socket{Path: c.ctl}
	if c.ready != "" {
		ctl = markedCtl{Ctl: ctl, ready: c.ready}
	}
	return ctl
}

// markedCtl writes the file ready after each call that succeeds,
// so that a readiness probe need not use the ctl socket itself. A mark
// that is not written shows as a Pod that is not ready.
type markedCtl struct {
	executor.Ctl
	ready string
}

func (m markedCtl) Call(ctx context.Context, method string, params ...any) ([]binrpc.Value, error) {
	v, err := m.Ctl.Call(ctx, method, params...)
	if err == nil {
		_ = os.WriteFile(m.ready, nil, 0o644)
	}
	return v, err
}

// probe returns 0 while the record in dir has Kamailio open to new calls,
// and 1 otherwise, with the reason on stderr.
func probe(dir string, stderr io.Writer) int {
	r, err := executor.ReadRecord(dir)
	if err == nil && (r.Closed || r.Lost || r.TermBehind) {
		err = fmt.Errorf("kamailio is closed to new calls: record closed %t, lost %t, term behind %t", r.Closed, r.Lost, r.TermBehind)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "voip-kamailio-executor: %v\n", err)
		return 1
	}
	return 0
}
