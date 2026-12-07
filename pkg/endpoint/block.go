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

package endpoint

import "net/netip"

// SchemaLine is the first line of a block's canonical bytes.
const SchemaLine = "dra-voip-block-v2"

// Authority says which side grants a block to relays.
type Authority string

const (
	AuthorityDRA      Authority = "dra"
	AuthorityBaseline Authority = "baseline"
)

// Listener is a socket a relay binds. Transport is "UDP" or "TCP".
type Listener struct {
	Transport string
	BindIP    netip.Addr
	Port      uint16
}

// Block is one endpoint block: the IPv4 addresses, the media port range and
// the two listeners a relay owns while it holds the block.
type Block struct {
	Realm         string
	LocalIP       netip.Addr
	AdvertisedIP  netip.Addr
	MediaFirst    uint16
	MediaLast     uint16
	GateIngress   Listener
	RelayBackend  Listener
	KamailioSetID uint32
	Authority     Authority
}

// FieldError reports a field that breaks a rule of the block schema.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }
