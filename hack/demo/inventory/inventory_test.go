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

package inventory

import (
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// TestOwnerships draws again the inventory of a lab check run, whose
// manifests.yaml testdata/lab-check.yaml is, from its seed and the
// workers' names, addresses, machines and enrollment times.
func TestOwnerships(t *testing.T) {
	want, err := os.ReadFile("testdata/lab-check.yaml")
	if err != nil {
		t.Fatal(err)
	}
	nodes, ips := []string{"worker-a", "worker-b"}, []string{"10.77.0.11", "10.77.0.12"}
	machines := []string{"7c355ab0-e830-56cc-aa5c-8b3b328b2908", "a1fe0485-5b9a-55de-8c7b-b40447deca69"}
	at := time.Date(2026, 12, 17, 4, 32, 46, 37333844, time.UTC)
	eos, err := Ownerships(nodes, ips, machines, 2, 1797481862, 0, endpoint.AuthorityDRA, at)
	if err != nil {
		t.Fatal(err)
	}
	// The second worker enrolled 7320 ns later.
	eos[1].Spec.Owners[0].At = at.Add(7320).Format(time.RFC3339Nano)
	var b bytes.Buffer
	objs := []any{eos[0], eos[1]}
	if err := Write(&b, objs...); err != nil {
		t.Fatal(err)
	}
	if got := b.String() + fmt.Sprintf("# seed %d\n", 1797481862); got != string(want) {
		t.Errorf("drawn again:\n%s\nwant\n%s", got, want)
	}
	fixed, err := Ownerships(nodes, ips, machines, 2, 0, 0, endpoint.AuthorityDRA, at)
	if err != nil || fixed[0].Spec.Blocks[0].GateIngress.Port != 25001 || fixed[1].Spec.Blocks[1].KamailioSetID != 4 {
		t.Errorf("fixed inventory: %+v, %v; want gate port 25001 first and set 4 last", fixed, err)
	}
}

// TestDrawnSkipsHeldPorts checks that no drawn block covers a port of
// heldPorts, and that each block starts after the one before it.
func TestDrawnSkipsHeldPorts(t *testing.T) {
	for _, tc := range []struct {
		blocks int
		ports  int64
	}{{2, 3072}, {8, 0}} {
		for seed := range uint64(1000) {
			eos, err := Ownerships([]string{"worker-a"}, []string{"10.77.0.11"}, []string{"7c355ab0-e830-56cc-aa5c-8b3b328b2908"},
				tc.blocks, seed+1, tc.ports, endpoint.AuthorityDRA, time.Time{})
			if err != nil {
				t.Fatalf("%d blocks of %d ports, seed %d: %v", tc.blocks, tc.ports, seed+1, err)
			}
			last := int64(1023)
			for _, b := range eos[0].Spec.Blocks {
				if b.MediaFirst <= last {
					t.Errorf("%d blocks of %d ports, seed %d: media ports from %d, want them after %d", tc.blocks, tc.ports, seed+1, b.MediaFirst, last)
				}
				last = b.MediaLast
				for _, p := range []int64{5355, 8472, 9500} {
					if b.MediaFirst <= p && p <= b.MediaLast {
						t.Errorf("%d blocks of %d ports, seed %d: media ports %d to %d cover %d", tc.blocks, tc.ports, seed+1, b.MediaFirst, b.MediaLast, p)
					}
				}
			}
		}
	}
}

func TestSkipHeld(t *testing.T) {
	for _, tc := range []struct{ first, width, want int64 }{
		{2282, 3072, 2282}, {2284, 3072, 5356}, {5356, 3072, 5356}, {8428, 3072, 9502}, {8472, 4, 8474}, {20256, 256, 20256},
	} {
		if got := SkipHeld(tc.first, tc.width); got != tc.want {
			t.Errorf("SkipHeld(%d, %d) = %d, want %d", tc.first, tc.width, got, tc.want)
		}
	}
}
