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
	"testing"

	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// published is the slices the helper writes for entries in generation gen.
func published(entries []Entry, gen int64) []*resourceapi.ResourceSlice {
	pool := Resources(node, entries).Pools[node]
	var out []*resourceapi.ResourceSlice
	for i, s := range pool.Slices {
		out = append(out, &resourceapi.ResourceSlice{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-g%d-%d", node, gen, i)},
			Spec: resourceapi.ResourceSliceSpec{Devices: s.Devices,
				Pool: resourceapi.ResourcePool{Name: node, Generation: gen, ResourceSliceCount: int64(len(pool.Slices))}}})
	}
	return out
}

func TestDifferences(t *testing.T) {
	a, b := entry(t, 0, "Available"), entry(t, 1, "Prepared")
	held := b
	held.State = "Starting"
	half := published([]Entry{a, b}, 2)
	half[0].Spec.Pool.ResourceSliceCount = 2
	for name, c := range map[string]struct {
		want []Entry
		got  []*resourceapi.ResourceSlice
		diff []string
	}{
		"same":                  {[]Entry{a, b}, published([]Entry{a, b}, 1), nil},
		"older generation left": {[]Entry{a, b}, append(published([]Entry{a}, 1), published([]Entry{a, b}, 2)...), nil},
		"deleted":               {[]Entry{a, b}, nil, []string{"0 slices of generation 0, want 1", "device " + a.Name + " is not published", "device " + b.Name + " is not published"}},
		"taint not updated":     {[]Entry{a, b}, published([]Entry{a, held}, 1), []string{"device " + b.Name + ` has taints "dra.voip/state=Starting:NoSchedule", want "dra.voip/state=Prepared:NoSchedule"`}},
		"device left out":       {[]Entry{a, b}, published([]Entry{a}, 1), []string{"device " + b.Name + " is not published"}},
		"device not expected":   {[]Entry{a}, published([]Entry{a, b}, 1), []string{"device " + b.Name + " is published, not expected"}},
		"slice of two":          {[]Entry{a, b}, half, []string{"slice " + node + "-g2-0 has resourceSliceCount 2, want 1"}},
	} {
		if got := differences(Resources(node, c.want).Pools[node], c.got); !slices.Equal(got, c.diff) {
			t.Errorf("%s: %q, want %q", name, got, c.diff)
		}
	}
}
