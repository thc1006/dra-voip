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

// Package kube is the client of the dra.voip API that the planner, the
// controller and the node share.
package kube

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// RESTConfig loads kubeconfig, or with an empty name the default loading
// rules, which fall back to the in-cluster config.
func RESTConfig(kubeconfig string) (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).ClientConfig()
}

// ParseManagedNamespaces splits a --managed-namespaces list, nil if it is
// empty. It refuses an empty name, which a client takes for every
// namespace, a name the API server refuses for a Namespace, and a name
// listed twice.
func ParseManagedNamespaces(list string) ([]string, error) {
	if list == "" {
		return nil, nil
	}
	names := strings.Split(list, ",")
	for i, ns := range names {
		if ns == "" {
			return nil, fmt.Errorf("--managed-namespaces %q has an empty namespace", list)
		}
		if msgs := validation.ValidateNamespaceName(ns, false); len(msgs) > 0 {
			return nil, fmt.Errorf("--managed-namespaces %q: %q is not a namespace name: %s", list, ns, strings.Join(msgs, "; "))
		}
		if slices.Contains(names[:i], ns) {
			return nil, fmt.Errorf("--managed-namespaces %q lists %s twice", list, ns)
		}
	}
	return names, nil
}
