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

package soak

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/m04"
)

// additions checks that a new block changed no block, device, RelayEpoch,
// endpoint or relay container that was there before it.
func additions(dir string, f *findings) {
	adds, _ := filepath.Glob(filepath.Join(dir, "additions", "*"))
	if len(adds) == 0 {
		f.voidf("no block was added")
	}
	for _, add := range adds {
		var eos, eosAfter v1alpha1.EndpointOwnershipList
		var res, resAfter v1alpha1.RelayEpochList
		var slicesBefore, slicesAfter resourceapi.ResourceSliceList
		var pods, podsAfter corev1.PodList
		name := filepath.Base(add)
		block, err := os.ReadFile(filepath.Join(add, "block.txt"))
		points, perr := os.ReadFile(filepath.Join(add, "before", "endpoints.txt"))
		pointsAfter, aerr := os.ReadFile(filepath.Join(add, "after", "endpoints.txt"))
		if err := errors.Join(err, perr, aerr,
			g2.ReadJSON(add, "before/endpointownerships.json", &eos), g2.ReadJSON(add, "after/endpointownerships.json", &eosAfter),
			g2.ReadJSON(add, "before/relayepochs.json", &res), g2.ReadJSON(add, "after/relayepochs.json", &resAfter),
			g2.ReadJSON(add, "before/resourceslices.json", &slicesBefore), g2.ReadJSON(add, "after/resourceslices.json", &slicesAfter),
			g2.ReadJSON(add, "before/pods.json", &pods), g2.ReadJSON(add, "after/pods.json", &podsAfter)); err != nil {
			f.voidf("addition %s: %v", name, err)
			continue
		}
		for _, eo := range eos.Items {
			i := slices.IndexFunc(eosAfter.Items, func(a v1alpha1.EndpointOwnership) bool { return a.Name == eo.Name })
			if i < 0 || len(eosAfter.Items[i].Spec.Blocks) < len(eo.Spec.Blocks) ||
				!slices.Equal(eosAfter.Items[i].Spec.Blocks[:len(eo.Spec.Blocks)], eo.Spec.Blocks) {
				f.failf("addition %s changed the blocks of record %s", name, eo.Name)
			}
		}
		var kept []string
		for _, re := range res.Items {
			if !live(re.Status.Node.Phase) {
				continue
			}
			kept = append(kept, re.Spec.Block)
			if !strings.Contains(string(points), "/"+re.Spec.ClaimUID+"/") {
				f.voidf("addition %s: no endpoint file of RelayEpoch %s before it", name, re.Name)
			}
			i := slices.IndexFunc(resAfter.Items, func(a v1alpha1.RelayEpoch) bool { return a.Name == re.Name })
			if i < 0 || resAfter.Items[i].Spec != re.Spec || resAfter.Items[i].Status.Node.Phase != re.Status.Node.Phase {
				f.failf("addition %s changed RelayEpoch %s", name, re.Name)
			}
		}
		if err := m04.Gained(slicesBefore.Items, slicesAfter.Items, strings.TrimSpace(string(block)), kept...); err != nil {
			f.failf("addition %s: %v", name, err)
		}
		for l := range strings.Lines(string(points)) {
			if !slices.Contains(slices.Collect(strings.Lines(string(pointsAfter))), l) {
				f.failf("addition %s changed the endpoint file %q", name, strings.TrimSpace(l))
			}
		}
		for _, p := range pods.Items {
			i := slices.IndexFunc(podsAfter.Items, func(a corev1.Pod) bool { return a.UID == p.UID })
			if i < 0 || !equality.Semantic.DeepEqual(containers(p), containers(podsAfter.Items[i])) {
				f.failf("addition %s restarted or removed Pod %s", name, p.Name)
			}
		}
	}
}

// containers returns the IDs of p's containers by name.
func containers(p corev1.Pod) map[string]string {
	out := map[string]string{}
	for _, c := range p.Status.ContainerStatuses {
		out[c.Name] = c.ContainerID
	}
	return out
}
