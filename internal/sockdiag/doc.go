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

// Package sockdiag lists the sockets of the current network namespace with
// netlink sock_diag, which also sees TCP sockets that are only bound.
package sockdiag

import "net/netip"

// Proto is the transport protocol of a dump.
type Proto int

const (
	UDP Proto = iota + 1
	TCP
)

// Socket is one socket of a dump.
type Socket struct {
	Family uint8 // AF_INET or AF_INET6
	Proto  Proto
	Local  netip.AddrPort
	V6Only bool // INET_DIAG_SKV6ONLY was 1
	Inode  uint64
	UID    uint32 // of the socket's creator
	State  uint8
}

// Dump is the result of one scan. Only a Complete dump says anything about
// the sockets that are absent from it.
type Dump struct {
	Sockets  []Socket
	Complete bool
}
