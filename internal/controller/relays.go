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
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

// inputName is the administrator's list of a managed namespace's relays.
const inputName = "voip-relays"

// relayInput returns the relays of an input ConfigMap, whose keys name
// them and whose values are "" or the comma-separated nodes they may run
// on. It leaves out an entry whose name is not a Pod name, which also
// keeps the ledger's own keys out, or whose node is not a hostname label.
func relayInput(cm *corev1.ConfigMap) (map[string][]string, []error) {
	notHostname := func(n string) bool { return n == "" || len(validation.IsValidLabelValue(n)) > 0 }
	relays := map[string][]string{}
	var errs []error
	for name, v := range cm.Data {
		if msgs := validation.IsDNS1123Subdomain(name); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("%s/%s: relay %q is not a Pod name: %s", cm.Namespace, cm.Name, name, strings.Join(msgs, "; ")))
			continue
		}
		var nodes []string
		if v != "" {
			nodes = strings.Split(v, ",")
		}
		if i := slices.IndexFunc(nodes, notHostname); i >= 0 {
			errs = append(errs, fmt.Errorf("%s/%s: relay %s has node %q, not a hostname", cm.Namespace, cm.Name, name, nodes[i]))
			continue
		}
		relays[name] = nodes
	}
	return relays, errs
}

// Relays creates the relay Pods listed in each managed namespace's
// voip-relays, in three steps: the ledger admits the name, the Pod is
// created with that name, and the ledger records the Pod's UID. A name in
// the ledger is never created again, and one left out of the input keeps
// its Pod.
type Relays struct {
	client kubernetes.Interface
	pod    RelayPod
	log    *slog.Logger

	// The relays admitted by this process whose Pod is not created yet,
	// by namespace/name.
	admitted map[string]*corev1.Pod
	// The messages already logged.
	logged map[string]bool
}

// NewRelays returns the Relays whose Pods run pod.
func NewRelays(c kubernetes.Interface, pod RelayPod, log *slog.Logger) *Relays {
	return &Relays{client: c, pod: pod, log: log, admitted: map[string]*corev1.Pod{}, logged: map[string]bool{}}
}

// once is true the first time it is called with key.
func (r *Relays) once(key string) bool {
	if r.logged[key] {
		return false
	}
	r.logged[key] = true
	return true
}

// sync takes each relay of ns as far through the three steps as it goes.
func (r *Relays) sync(ctx context.Context, ns string) error {
	l, err := r.client.CoreV1().ConfigMaps(ns).Get(ctx, ledgerName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	_, err = r.client.ResourceV1().ResourceClaimTemplates(ns).Get(ctx, templateName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if l, err = r.admit(ctx, l, err == nil); err != nil {
		return err
	}
	if err := r.createAdmitted(ctx, ns); err != nil {
		return err
	}
	return r.recordUIDs(ctx, l)
}

// admit writes each new relay of the input into the ledger l, the point
// from which its Pod is created, and returns the ledger as written.
func (r *Relays) admit(ctx context.Context, l *corev1.ConfigMap, hasTemplate bool) (*corev1.ConfigMap, error) {
	cms := r.client.CoreV1().ConfigMaps(l.Namespace)
	in, err := cms.Get(ctx, inputName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	relays, errs := relayInput(in)
	for _, err := range errs {
		if r.once(err.Error()) {
			r.log.Warn("relay left out", "err", err)
		}
	}
	if !hasTemplate {
		if l, err = startTemplate(ctx, r.client, l); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(relays)) {
		if _, ok := l.Data[name]; ok {
			continue
		}
		if l, err = writeLedger(ctx, cms, l, name, ""); err != nil {
			return nil, err
		}
		r.admitted[l.Namespace+"/"+name] = r.pod.pod(l.Namespace, name, relays[name], string(l.UID)+"/"+l.ResourceVersion)
	}
	return l, nil
}

// createAdmitted creates the Pods of the relays of ns that this process
// admitted, whatever the ledger is now: an admitted name is not given up.
func (r *Relays) createAdmitted(ctx context.Context, ns string) error {
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(r.admitted)) {
		pod := r.admitted[key]
		if pod.Namespace != ns {
			continue
		}
		_, err := r.client.CoreV1().Pods(ns).Create(ctx, pod, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			errs = append(errs, err)
			continue
		}
		r.log.Info("relay created", "namespace", ns, "relay", pod.Name, "admittedBy", pod.Annotations[admittedByAnnotation])
		delete(r.admitted, key)
	}
	return errors.Join(errs...)
}

// recordUIDs writes into the ledger l the UID of each relay Pod it lacks.
// It creates no Pod: one admitted before a restart may have been created
// and deleted.
func (r *Relays) recordUIDs(ctx context.Context, l *corev1.ConfigMap) error {
	for _, name := range slices.Sorted(maps.Keys(l.Data)) {
		if l.Data[name] != "" || r.admitted[l.Namespace+"/"+name] != nil {
			continue
		}
		pod, err := r.client.CoreV1().Pods(l.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if l, err = writeLedger(ctx, r.client.CoreV1().ConfigMaps(l.Namespace), l, name, string(pod.UID)); err != nil {
			return err
		}
	}
	return nil
}
