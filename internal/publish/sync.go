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

package publish

import (
	"fmt"
	"slices"
	"strings"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/dynamic-resource-allocation/resourceslice"
)

// differences lists how got, the node's ResourceSlices, differs from
// pool: slices of the latest generation that do not make up the pool,
// and devices missing, not expected or with other taints. It is empty
// when they match.
func differences(pool resourceslice.Pool, got []*resourceapi.ResourceSlice) []string {
	var gen int64
	for _, s := range got {
		gen = max(gen, s.Spec.Pool.Generation)
	}
	var out []string
	n, published := 0, map[string]string{}
	for _, s := range got {
		if s.Spec.Pool.Generation != gen {
			continue
		}
		n++
		if c := s.Spec.Pool.ResourceSliceCount; c != int64(len(pool.Slices)) {
			out = append(out, fmt.Sprintf("slice %s has resourceSliceCount %d, want %d", s.Name, c, len(pool.Slices)))
		}
		for _, d := range s.Spec.Devices {
			published[d.Name] = taints(d)
		}
	}
	if n != len(pool.Slices) {
		out = append(out, fmt.Sprintf("%d slices of generation %d, want %d", n, gen, len(pool.Slices)))
	}
	want := map[string]bool{}
	for _, s := range pool.Slices {
		for _, d := range s.Devices {
			want[d.Name] = true
			p, ok := published[d.Name]
			switch {
			case !ok:
				out = append(out, fmt.Sprintf("device %s is not published", d.Name))
			case p != taints(d):
				out = append(out, fmt.Sprintf("device %s has taints %q, want %q", d.Name, p, taints(d)))
			}
		}
	}
	for name := range published {
		if !want[name] {
			out = append(out, fmt.Sprintf("device %s is published, not expected", name))
		}
	}
	slices.Sort(out)
	return out
}

// taints is d's taints as key=value:effect, comma-separated.
func taints(d resourceapi.Device) string {
	var t []string
	for _, x := range d.Taints {
		t = append(t, x.Key+"="+x.Value+":"+string(x.Effect))
	}
	return strings.Join(t, ",")
}
