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
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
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
	KamailioSetID uint32
	Authority     Authority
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

// parseRealm requires 1 to 63 characters. Their set is undecided/D-16, so
// only DNS-1123 labels pass.
func parseRealm(s string) error {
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

// parseSetID requires at least 1. The upper bound is undecided/D-17, so
// only int32 values pass.
func parseSetID(n int64) (uint32, error) {
	switch {
	case n < 1:
		return 0, &FieldError{Field: "kamailioSetID", Reason: fmt.Sprintf("%d is less than 1", n)}
	case n > math.MaxInt32:
		return 0, &UndecidedError{ID: "D-17", Field: "kamailioSetID"}
	}
	return uint32(n), nil
}

func parseAuthority(s string) (Authority, error) {
	if a := Authority(s); a == AuthorityDRA || a == AuthorityBaseline {
		return a, nil
	}
	return "", &FieldError{Field: "authority", Reason: fmt.Sprintf("%q is neither dra nor baseline", s)}
}
