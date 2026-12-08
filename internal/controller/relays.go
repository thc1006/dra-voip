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
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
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
