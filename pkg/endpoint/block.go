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

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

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
	KamailioSetID int32
	Authority     Authority
}

// RawListener is a Listener as written in an inventory or ownership record.
type RawListener struct {
	Transport, BindIP string
	Port              int64
}

// RawBlock is a Block as written in an inventory or ownership record.
type RawBlock struct {
	Realm, LocalIP, AdvertisedIP string
	MediaFirst, MediaLast        int64
	GateIngress, RelayBackend    RawListener
	KamailioSetID                int64
	Authority                    string
}

var loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// ParseBlock validates r. Its error is the first *FieldError in field order
// or, without one, the first *UndecidedError: whatever the open questions
// decide, a block that breaks a settled rule stays invalid.
func ParseBlock(r RawBlock) (Block, error) {
	var field, undecided error
	check := func(err error) {
		if _, ok := errors.AsType[*UndecidedError](err); ok {
			undecided = cmp.Or(undecided, err)
		} else {
			field = cmp.Or(field, err)
		}
	}
	var err error
	b := Block{Realm: r.Realm}
	check(ParseRealm(r.Realm))
	b.LocalIP, err = parseIP("localIP", r.LocalIP)
	check(err)
	b.AdvertisedIP, err = parseIP("advertisedIP", r.AdvertisedIP)
	check(err)
	b.MediaFirst, b.MediaLast, err = parseMedia(r.MediaFirst, r.MediaLast)
	check(err)
	// The gate binds localIP; if that is invalid, the error is already there.
	b.GateIngress, err = parseListener("gateIngress", r.GateIngress, "UDP", r.LocalIP, b.LocalIP)
	check(err)
	b.RelayBackend, err = parseListener("relayBackend", r.RelayBackend, "TCP", "127.0.0.1", loopback)
	check(err)
	b.KamailioSetID, err = parseSetID(r.KamailioSetID)
	check(err)
	b.Authority, err = parseAuthority(r.Authority)
	check(err)
	if err := cmp.Or(field, undecided); err != nil {
		return Block{}, err
	}
	return b, nil
}

// ParseBlockEntry parses entry e of an EndpointOwnership with spec s and
// checks that e carries the block's device name.
func ParseBlockEntry(s v1alpha1.EndpointOwnershipSpec, e v1alpha1.BlockEntry) (Block, error) {
	raw := func(l v1alpha1.ListenerSpec) RawListener {
		return RawListener{Transport: l.Transport, BindIP: l.BindIP, Port: int64(l.Port)}
	}
	b, err := ParseBlock(RawBlock{Realm: s.Realm, LocalIP: s.LocalIP, AdvertisedIP: e.AdvertisedIP,
		MediaFirst: e.MediaFirst, MediaLast: e.MediaLast, GateIngress: raw(e.GateIngress), RelayBackend: raw(e.RelayBackend),
		KamailioSetID: int64(e.KamailioSetID), Authority: e.Authority})
	if err != nil {
		return Block{}, err
	}
	return b, CheckName(e.Name, b)
}

// parseMedia requires an even first and an odd last port in 1 to 65535,
// spanning a multiple of 4 ports.
func parseMedia(first, last int64) (uint16, uint16, error) {
	for _, f := range []struct {
		name string
		port int64
	}{{"mediaFirst", first}, {"mediaLast", last}} {
		if f.port < 1 || f.port > math.MaxUint16 {
			return 0, 0, &FieldError{Field: f.name, Reason: fmt.Sprintf("%d is outside 1 to 65535", f.port)}
		}
	}
	switch {
	case first%2 != 0:
		return 0, 0, &FieldError{Field: "mediaFirst", Reason: fmt.Sprintf("%d is odd", first)}
	case last%2 != 1:
		return 0, 0, &FieldError{Field: "mediaLast", Reason: fmt.Sprintf("%d is even", last)}
	case last <= first:
		return 0, 0, &FieldError{Field: "mediaLast", Reason: fmt.Sprintf("%d is not above mediaFirst %d", last, first)}
	case (last-first+1)%4 != 0:
		return 0, 0, &FieldError{Field: "mediaLast", Reason: fmt.Sprintf("%d ports, not a multiple of 4", last-first+1)}
	}
	return uint16(first), uint16(last), nil
}

// parseListener requires the transport and bind address of the listener's
// role. Ports outside 1 to 65535 are undecided/D-18.
func parseListener(field string, l RawListener, transport, bindIP string, bind netip.Addr) (Listener, error) {
	switch {
	case l.Transport != transport:
		return Listener{}, &FieldError{Field: field + ".transport", Reason: fmt.Sprintf("%q, want %s", l.Transport, transport)}
	case l.BindIP != bindIP:
		return Listener{}, &FieldError{Field: field + ".bindIP", Reason: fmt.Sprintf("%q, want %s", l.BindIP, bindIP)}
	case l.Port < 1 || l.Port > math.MaxUint16:
		return Listener{}, &UndecidedError{ID: "D-18", Field: field + ".port"}
	}
	return Listener{Transport: transport, BindIP: bind, Port: uint16(l.Port)}, nil
}

// FieldError reports a field that breaks a rule of the block schema.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }

// ParseIPv4 parses a block's localIP or advertisedIP: IPv4 in canonical
// dotted decimal, not 0.0.0.0. Addresses in 0.0.0.0/8, 127.0.0.0/8,
// 169.254.0.0/16 and 224.0.0.0/3 are undecided/P-5.
func ParseIPv4(s string) (netip.Addr, error) {
	ip, err := netip.ParseAddr(s)
	switch {
	case err != nil:
		return netip.Addr{}, err
	case !ip.Is4():
		return netip.Addr{}, fmt.Errorf("%s is not an IPv4 address", s)
	case ip.String() != s:
		return netip.Addr{}, fmt.Errorf("%q is not in canonical form", s)
	case ip.IsUnspecified():
		return netip.Addr{}, fmt.Errorf("%s is a wildcard", s)
	}
	if a := ip.As4(); a[0] == 0 || a[0] == 127 || a[0] == 169 && a[1] == 254 || a[0] >= 224 {
		return netip.Addr{}, &UndecidedError{ID: "P-5"}
	}
	return ip, nil
}

// parseIP is ParseIPv4 for a field. Only localIP is required to be
// canonical, so another spelling of an IPv4 address in advertisedIP is
// undecided/D-15, unless it spells the wildcard.
func parseIP(field, s string) (netip.Addr, error) {
	ip, err := ParseIPv4(s)
	if err == nil {
		return ip, nil
	}
	if ue, ok := errors.AsType[*UndecidedError](err); ok {
		return ip, &UndecidedError{ID: ue.ID, Field: field}
	}
	if v4, ok := otherSpelling(s); ok && field == "advertisedIP" && !v4.IsUnspecified() {
		return ip, &UndecidedError{ID: "D-15", Field: field}
	}
	return ip, &FieldError{Field: field, Reason: err.Error()}
}

// otherSpelling returns the IPv4 address that s spells as four decimal
// octets with leading zeros, or as IPv4-mapped IPv6.
func otherSpelling(s string) (netip.Addr, bool) {
	if ip, err := netip.ParseAddr(s); err == nil && ip.Is4In6() && ip.Zone() == "" {
		return ip.Unmap(), true
	}
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return netip.Addr{}, false
	}
	var a [4]byte
	padded := false
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 8)
		if err != nil {
			return netip.Addr{}, false
		}
		a[i] = byte(n)
		padded = padded || len(p) > 1 && p[0] == '0'
	}
	return netip.AddrFrom4(a), padded
}

var labelPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ParseRealm requires 1 to 63 characters. Their set is undecided/D-16, so
// only DNS-1123 labels pass.
func ParseRealm(s string) error {
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return &FieldError{Field: "realm", Reason: "required"}
	case n > 63:
		return &FieldError{Field: "realm", Reason: fmt.Sprintf("%d characters, more than 63", n)}
	case !labelPattern.MatchString(s):
		return &UndecidedError{ID: "D-16", Field: "realm"}
	}
	return nil
}

// parseSetID requires 1 to 2147483647: Kamailio reads set ids back as
// signed ints.
func parseSetID(n int64) (int32, error) {
	if n < 1 || n > math.MaxInt32 {
		return 0, &FieldError{Field: "kamailioSetID", Reason: fmt.Sprintf("%d is outside 1 to 2147483647", n)}
	}
	return int32(n), nil
}

func parseAuthority(s string) (Authority, error) {
	if a := Authority(s); a == AuthorityDRA || a == AuthorityBaseline {
		return a, nil
	}
	return "", &FieldError{Field: "authority", Reason: fmt.Sprintf("%q is neither dra nor baseline", s)}
}
