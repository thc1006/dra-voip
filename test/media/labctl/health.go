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

package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Health is what the cluster says of dra-voip: the number of conflicts of
// each EndpointOwnership, the BlockQuarantines, and the state of each
// dra.voip device by <node>/<device>: its dra.voip/state taint's value,
// which every block but an Available one has, or Available.
type Health struct {
	Conflicts   map[string]int    `json:"conflicts"`
	Quarantines []string          `json:"quarantines"`
	Devices     map[string]string `json:"devices"`
}

// readHealth reads Health with kubectl in cp. A cluster without the
// dra.voip API, as up leaves the lab, has none of them.
func readHealth(ctx context.Context, e Env) (Health, error) {
	h := Health{Conflicts: map[string]int{}, Devices: map[string]string{}}
	cp, err := e.Lab.VM("cp")
	if err != nil {
		return h, err
	}
	// A hung API server must not hold a snapshot or a revert.
	kubectl := []string{"sudo", "-n", "kubectl", "--kubeconfig", adminConf, "--request-timeout=1m"}
	out, err := e.onVM(ctx, cp, append(kubectl, "api-resources", "--api-group", "dra.voip", "-o", "name")...)
	if err != nil {
		return h, err
	}
	kinds := []string{"resourceslices"}
	for _, r := range strings.Fields(string(out)) {
		if r == "endpointownerships.dra.voip" || r == "blockquarantines.dra.voip" {
			kinds = append(kinds, r)
		}
	}
	out, err = e.onVM(ctx, cp, append(kubectl, "get", strings.Join(kinds, ","), "-o", "json")...)
	if err != nil {
		return h, err
	}
	var list struct {
		Items []struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Driver   string
				NodeName string
				Devices  []struct {
					Name   string
					Taints []struct{ Key, Value string }
				}
			}
			Status struct{ Conflicts []json.RawMessage }
		}
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return h, fmt.Errorf("kubectl get %s: %w", strings.Join(kinds, ","), err)
	}
	for _, it := range list.Items {
		switch it.Kind {
		case "EndpointOwnership":
			h.Conflicts[it.Metadata.Name] = len(it.Status.Conflicts)
		case "BlockQuarantine":
			h.Quarantines = append(h.Quarantines, it.Metadata.Name)
		case "ResourceSlice":
			if it.Spec.Driver != "dra.voip" {
				continue
			}
			for _, d := range it.Spec.Devices {
				state := "Available"
				for _, t := range d.Taints {
					if t.Key == "dra.voip/state" {
						state = t.Value
					}
				}
				h.Devices[it.Spec.NodeName+"/"+d.Name] = state
			}
		}
	}
	return h, nil
}

// checkHealth wants the cluster's Health after a revert as base, the one
// recorded with the base snapshot: the same conflicts, no BlockQuarantine
// more, the same devices, and every one Available. A snapshot without a
// record is of a cluster without dra-voip.
func checkHealth(got Health, base *Health) error {
	var want Health
	if base != nil {
		want = *base
	}
	var errs []error
	if !maps.Equal(got.Conflicts, want.Conflicts) {
		errs = append(errs, fmt.Errorf("EndpointOwnership conflicts %v, at the snapshot %v", got.Conflicts, want.Conflicts))
	}
	for _, q := range got.Quarantines {
		if !slices.Contains(want.Quarantines, q) {
			errs = append(errs, fmt.Errorf("BlockQuarantine %s is new", q))
		}
	}
	if !maps.Equal(got.Devices, want.Devices) {
		errs = append(errs, fmt.Errorf("dra.voip devices %v, at the snapshot %v", got.Devices, want.Devices))
	}
	var busy []string
	for d, s := range got.Devices {
		if s != "Available" {
			busy = append(busy, d+" "+s)
		}
	}
	if len(busy) > 0 {
		slices.Sort(busy)
		errs = append(errs, fmt.Errorf("blocks not Available: %s", strings.Join(busy, ", ")))
	}
	return errors.Join(errs...)
}
