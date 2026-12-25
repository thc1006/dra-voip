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

package g0a

import (
	"context"
	"fmt"

	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// MediaSockets returns how many UDP sockets of this network namespace are
// bound to r's address and media ports. Sockets that close during a longer
// answer can make the count wrong, so MediaSockets asks for fewer ports at a
// time until each answer fits in one short datagram.
func MediaSockets(ctx context.Context, r topology.Relay) (int, error) {
	d, err := sockdiag.ReadBound(ctx, sockdiag.UDP, r.IP, r.MediaMin, r.MediaMax)
	if err != nil {
		return 0, err
	}
	if !d.Complete {
		if r.MediaMin == r.MediaMax {
			return 0, fmt.Errorf("too many sockets on port %d to count", r.MediaMin)
		}
		lo, hi := r, r
		lo.MediaMax = r.MediaMin + (r.MediaMax-r.MediaMin)/2
		hi.MediaMin = lo.MediaMax + 1
		n, err := MediaSockets(ctx, lo)
		if err != nil {
			return 0, err
		}
		m, err := MediaSockets(ctx, hi)
		return n + m, err
	}
	n := 0
	for _, s := range d.Sockets {
		if r.InMedia(s.Local) {
			n++
		}
	}
	return n, nil
}
