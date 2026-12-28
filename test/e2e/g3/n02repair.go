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

package g3

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/nat"
)

// ingressIP is the address that n02repair.sh gives the ingress.
var ingressIP = netip.MustParseAddr("10.77.0.9")

// N02Repair judges a run of test/e2e/g3/n02repair.sh: the steps that move
// a port range of the ingress's address from worker-a to worker-b.
func N02Repair(dir string) ([]g1.Observation, error) {
	return []g1.Observation{repairSteps(dir)}, nil
}

// repairSteps judges that each step of the product succeeded, and that the
// AddressPartition then says so: the range of worker-a's record is retired,
// and the same range is worker-b's, with the SHA-256 of revoked.json, what
// the ingress did to revoke it, as its revocationRef. It is void when that
// file is not of a revocation of the range that left no flow.
func repairSteps(dir string) g1.Observation {
	const kind = "n02-repair-steps"
	stopped, err := readLine(filepath.Join(dir, "stopped-at"))
	if err == nil {
		return g1.NewObservation(kind, []string{"the repair stopped at " + stopped}, nil)
	}
	var voids []string
	if !errors.Is(err, fs.ErrNotExist) {
		voids = append(voids, err.Error())
	}
	var parts v1alpha1.AddressPartitionList
	var eos v1alpha1.EndpointOwnershipList
	if err := errors.Join(readList(filepath.Join(dir, "partitions.json"), &parts), readList(filepath.Join(dir, "records-end.json"), &eos)); err != nil {
		return g1.NewObservation(kind, nil, append(voids, err.Error()))
	}
	i := slices.IndexFunc(parts.Items, func(p v1alpha1.AddressPartition) bool { return p.Spec.AdvertisedIP == ingressIP.String() })
	if i < 0 {
		return g1.NewObservation(kind, []string{"no AddressPartition of " + ingressIP.String()}, voids)
	}
	of := func(node string) []v1alpha1.AddressRange {
		return slices.DeleteFunc(slices.Clone(parts.Items[i].Spec.Ranges), func(r v1alpha1.AddressRange) bool {
			return !slices.ContainsFunc(eos.Items, func(eo v1alpha1.EndpointOwnership) bool {
				o := eo.Spec.Owners
				return eo.Name == r.Record && len(o) > 0 && o[len(o)-1].NodeName == node
			})
		})
	}
	a, b := of("worker-a"), of("worker-b")
	if len(a) != 1 || len(b) != 1 || a[0].First != b[0].First || a[0].Last != b[0].Last || !a[0].Retired || b[0].Retired {
		return g1.NewObservation(kind, []string{fmt.Sprintf("the ranges of worker-a's record are %+v and of worker-b's %+v, not one, retired and in effect", a, b)}, voids)
	}
	if b[0].RevocationRef == "" {
		return g1.NewObservation(kind, []string{"worker-b's range has no revocationRef"}, voids)
	}
	file := filepath.Join(dir, "revoked.json")
	var did struct {
		Forward nat.Forward
		Left    []nat.Mapping
	}
	if err := readJSON(file, &did); err != nil {
		return g1.NewObservation(kind, nil, append(voids, err.Error()))
	}
	revoked, err := os.ReadFile(file)
	if err != nil {
		return g1.NewObservation(kind, nil, append(voids, err.Error()))
	}
	if f := did.Forward; f.To.IsValid() || int64(f.First) != b[0].First || int64(f.Last) != b[0].Last || len(did.Left) > 0 {
		voids = append(voids, fmt.Sprintf("revoked.json has %+v, not the range of worker-b's record revoked with no flow left", did))
	}
	var fails []string
	sum := sha256.Sum256(revoked)
	if ref := hex.EncodeToString(sum[:]); b[0].RevocationRef != ref {
		fails = append(fails, fmt.Sprintf("worker-b's range has revocationRef %q, not %s", b[0].RevocationRef, ref))
	}
	return g1.NewObservation(kind, fails, voids)
}
