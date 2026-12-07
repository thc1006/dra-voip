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

package sockdiag

import "net/netip"

// Scan is what a dump says about the sockets that collide with one
// listener: live sockets, whose owners can be looked up, orphans, and
// whether the dump was complete.
type Scan struct {
	Live     []Socket // inode is not 0, so the owner can be looked up
	Orphan   []Socket // inode 0: TIME_WAIT or a closing orphan, no owner
	Complete bool
}

// Occupied scans d for sockets of p on a port from first to last that an
// IPv4 listener bound to bind would collide with: bound to bind or 0.0.0.0,
// to either mapped into IPv6, or to :: without IPV6_V6ONLY. A bind that is
// not IPv4 gives an incomplete scan.
func Occupied(d Dump, bind netip.Addr, p Proto, first, last uint16) Scan {
	if !bind.Is4() {
		return Scan{}
	}
	s := Scan{Complete: d.Complete}
	for _, k := range d.Sockets {
		if port := k.Local.Port(); k.Proto != p || port < first || port > last || !collides(k, bind) {
			continue
		}
		if k.Inode == 0 {
			s.Orphan = append(s.Orphan, k)
		} else {
			s.Live = append(s.Live, k)
		}
	}
	return s
}

func collides(s Socket, bind netip.Addr) bool {
	a := s.Local.Addr()
	if a.Is6() && !a.Is4In6() {
		return a.IsUnspecified() && !s.V6Only
	}
	a = a.Unmap()
	return a == bind || a.IsUnspecified() || bind.IsUnspecified()
}
