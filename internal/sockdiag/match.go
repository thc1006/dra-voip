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
// listener. Each use reads it by its own rule:
//
//   - cleaning evidence and clear-holder: Clear, where orphans count as gone;
//   - Prepare for all three ranges, and AuthorizeStart for media and
//     relayBackend: Grantable, where orphans mean retry, as a TIME_WAIT left
//     by a listener without SO_REUSEADDR can fail the bind;
//   - AuthorizeStart for gateIngress, which the relay has bound before it
//     asks: Live must hold exactly one socket, found among the caller's
//     fds, and an orphan or an incomplete scan means retry;
//   - the periodic scan: Periodic, where only live sockets have owners to
//     check.
//
// An incomplete scan decides nothing, except that for Grantable and
// cleaning evidence a live socket in it still holds the range.
type Scan struct {
	Live     []Socket // inode is not 0, so the owner can be looked up
	Orphan   []Socket // inode 0: TIME_WAIT or a closing orphan, no owner
	Complete bool
}

// Occupied scans d for sockets of p on a port from first to last that an
// IPv4 listener bound to bind would collide with: bound to bind or 0.0.0.0,
// to either mapped into IPv6, or to :: without IPV6_V6ONLY. A live socket
// counts once, however often d lists its inode. A bind that is not IPv4
// gives an incomplete scan.
func Occupied(d Dump, bind netip.Addr, p Proto, first, last uint16) Scan {
	if !bind.Is4() {
		return Scan{}
	}
	s := Scan{Complete: d.Complete}
	seen := map[uint64]bool{}
	for _, k := range d.Sockets {
		if port := k.Local.Port(); k.Proto != p || port < first || port > last || !collides(k, bind) {
			continue
		}
		switch {
		case k.Inode == 0:
			s.Orphan = append(s.Orphan, k)
		case !seen[k.Inode]:
			seen[k.Inode] = true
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

// Clear reports whether no live socket holds the range in a complete scan.
func (s Scan) Clear() bool {
	return s.Complete && len(s.Live) == 0
}

// Grantable reports whether the range is free (ok), or may become free
// soon (retry): no live socket holds the range, and the scan was
// incomplete or orphans hold it.
func (s Scan) Grantable() (ok, retry bool) {
	switch {
	case len(s.Live) > 0:
		return false, false
	case !s.Complete:
		return false, true
	case len(s.Orphan) > 0:
		return false, true
	}
	return true, false
}

// Periodic returns the live sockets whose owners the periodic scan checks.
// ok is false for an incomplete scan, which leaves the round undecided.
func (s Scan) Periodic() (live []Socket, ok bool) {
	if !s.Complete {
		return nil, false
	}
	return s.Live, true
}
