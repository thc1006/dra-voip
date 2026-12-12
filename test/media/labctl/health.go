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
	"fmt"
	"slices"
	"strings"
)

// Health is what the cluster says of dra-voip: the number of conflicts of
// each EndpointOwnership, the BlockQuarantines, and the dra.voip devices
// with a state taint, which every block but an Available one has.
type Health struct {
	Conflicts   map[string]int `json:"conflicts"`
	Quarantines []string       `json:"quarantines"`
	Tainted     []string       `json:"tainted"`
}

// readHealth reads Health with kubectl in cp. A cluster without the
// dra.voip API, as up leaves the lab, has none of them.
func readHealth(ctx context.Context, e Env) (Health, error) {
	h := Health{Conflicts: map[string]int{}}
	cp, err := e.Lab.VM("cp")
	if err != nil {
		return h, err
	}
	kubectl := []string{"sudo", "-n", "kubectl", "--kubeconfig", adminConf}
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
				Driver  string
				Devices []struct {
					Name   string
					Taints []struct{ Key string }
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
				if slices.ContainsFunc(d.Taints, func(t struct{ Key string }) bool { return t.Key == "dra.voip/state" }) {
					h.Tainted = append(h.Tainted, it.Metadata.Name+"/"+d.Name)
				}
			}
		}
	}
	return h, nil
}
