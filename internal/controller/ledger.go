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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

// The ledger of a managed namespace maps each relay name the controller
// admitted to its Pod's UID, "" until known, or createRefused once its
// Create was refused and no process sends it. The chart creates it, and the
// controller sets markerKey to its UID before the first template. On a
// ledger replaced since, the controller writes a token under tokenKey,
// which the administrator confirms in the annotation replacesAnnotation.
// Each admission writes RelayPod.Rules into rulesAnnotation.
const (
	ledgerName         = "voip-relays-ledger"
	markerKey          = "ledger_initialized"
	tokenKey           = "ledger_replaced_token"
	replacesAnnotation = "dra.voip/replaces-ledger"
	rulesAnnotation    = "dra.voip/relay-rules"
	createRefused      = "create-refused"
)

// writeLedger sets a key of the ledger as read, at its resourceVersion, and
// returns the ledger as written. An update replaces the whole object, so
// the labels and annotations go back as read.
func writeLedger(ctx context.Context, c typedcorev1.ConfigMapInterface, l *corev1.ConfigMap, key, value string) (*corev1.ConfigMap, error) {
	l = l.DeepCopy()
	if l.Data == nil {
		l.Data = map[string]string{}
	}
	l.Data[key] = value
	return c.Update(ctx, l, metav1.UpdateOptions{})
}

// startTemplate creates the claim template of ns once the ledger l holds
// the marker; it writes the marker if l has none. A template next to a
// ledger without the marker shows a ledger replaced since.
func startTemplate(ctx context.Context, c kubernetes.Interface, l *corev1.ConfigMap) (*corev1.ConfigMap, error) {
	cms := c.CoreV1().ConfigMaps(l.Namespace)
	var err error
	if _, ok := l.Data[markerKey]; !ok {
		if _, err = writeLedger(ctx, cms, l, markerKey, string(l.UID)); err != nil {
			return nil, err
		}
	}
	if l, err = cms.Get(ctx, ledgerName, metav1.GetOptions{}); err != nil {
		return nil, err
	}
	if l.Data[markerKey] != string(l.UID) {
		return nil, fmt.Errorf("%s/%s: %s is %q, not the ledger's UID %s", l.Namespace, ledgerName, markerKey, l.Data[markerKey], l.UID)
	}
	_, err = c.ResourceV1().ResourceClaimTemplates(l.Namespace).Create(ctx, claimTemplate(l.Namespace, string(l.UID)), metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		err = nil
	}
	return l, err
}
