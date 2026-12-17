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
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/topology"
)

// MediaSockets returns how many UDP sockets of this host are bound to r's
// address and media ports.
func MediaSockets(r topology.Relay) (int, error) {
	b, err := os.ReadFile("/proc/net/udp")
	if err != nil {
		return 0, err
	}
	// The kernel prints the address as a number in host byte order.
	ip := fmt.Sprintf("%08X:", binary.NativeEndian.Uint32(r.IP.AsSlice()))
	var n int
	for l := range strings.Lines(string(b)) {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		port, ok := strings.CutPrefix(f[1], ip)
		p, err := strconv.ParseUint(port, 16, 16)
		if ok && err == nil && uint16(p) >= r.MediaMin && uint16(p) <= r.MediaMax {
			n++
		}
	}
	return n, nil
}
