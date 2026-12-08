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
	"net/netip"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// kind is "" for nil, "field:<name>" for a *FieldError, the message of an
// *UndecidedError and "other" for anything else.
func kind(err error) string {
	if err == nil {
		return ""
	}
	if fe, ok := errors.AsType[*FieldError](err); ok {
		return "field:" + fe.Field
	}
	if ue, ok := errors.AsType[*UndecidedError](err); ok {
		return ue.Error()
	}
	return "other"
}

func TestUndecidedError(t *testing.T) {
	for _, tc := range []struct {
		err  UndecidedError
		want string
	}{
		{UndecidedError{ID: "D-18", Field: "gateIngress.port"}, "undecided/D-18: gateIngress.port"},
		{UndecidedError{ID: "P-5"}, "undecided/P-5"},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestParseIPv4(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"10.77.0.11", ""}, {"192.0.2.11", ""}, {"1.0.0.0", ""}, {"223.255.255.255", ""},
		{"126.255.255.255", ""}, {"128.0.0.0", ""}, {"169.253.255.255", ""}, {"169.255.0.0", ""},
		{"10.77.0.011", "other"}, {" 10.77.0.11", "other"}, {"10.77.0.11 ", "other"},
		{"10.77.0.256", "other"}, {"10.77.0.11%eth0", "other"}, {"", "other"},
		{"0.0.0.0", "other"}, {"2001:db8::1", "other"}, {"::ffff:10.77.0.11", "other"},
		{"0.1.2.3", "undecided/P-5"}, {"0.255.255.255", "undecided/P-5"},
		{"224.0.0.0", "undecided/P-5"}, {"239.0.0.1", "undecided/P-5"},
		{"255.255.255.255", "undecided/P-5"}, {"127.0.0.1", "undecided/P-5"},
		{"169.254.1.1", "undecided/P-5"},
	} {
		ip, err := ParseIPv4(tc.in)
		if got := kind(err); got != tc.want {
			t.Errorf("ParseIPv4(%q) = %v, want %q", tc.in, err, tc.want)
		}
		if err == nil && ip.String() != tc.in {
			t.Errorf("ParseIPv4(%q) = %v", tc.in, ip)
		}
	}
}

func TestIPFields(t *testing.T) {
	for _, tc := range []struct{ field, in, want string }{
		{"localIP", "10.77.0.11", ""},
		{"localIP", "10.77.0.011", "field:localIP"},
		{"localIP", "0.0.0.0", "field:localIP"}, {"localIP", "2001:db8::11", "field:localIP"},
		{"localIP", "224.0.0.1", "undecided/P-5: localIP"},
		{"localIP", "127.0.0.1", "undecided/P-5: localIP"},
		{"localIP", "::ffff:10.77.0.11", "field:localIP"},
		{"advertisedIP", "192.0.2.11", ""},
		// Only localIP must be canonical; whether to reject or rewrite
		// other forms of an IPv4 address is open, unless every reading
		// gives a wildcard.
		{"advertisedIP", "10.077.0.11", "undecided/D-15: advertisedIP"},
		{"advertisedIP", "10.77.0.0011", "undecided/D-15: advertisedIP"},
		{"advertisedIP", "::ffff:10.77.0.11", "undecided/D-15: advertisedIP"}, {"advertisedIP", "::ffff:10.77.0.11%eth0", "field:advertisedIP"},
		{"advertisedIP", "00.0.0.0", "field:advertisedIP"},
		{"advertisedIP", "::ffff:0.0.0.0", "field:advertisedIP"},
		{"advertisedIP", "10.077.0", "field:advertisedIP"},
		{"advertisedIP", "10.77.0.0256", "field:advertisedIP"},
		{"advertisedIP", "10.77.0", "field:advertisedIP"}, {"advertisedIP", "0.0.0.0", "field:advertisedIP"},
		{"advertisedIP", "2001:db8::11", "field:advertisedIP"},
		{"advertisedIP", "0.1.2.3", "undecided/P-5: advertisedIP"},
		{"advertisedIP", "169.254.1.1", "undecided/P-5: advertisedIP"},
	} {
		ip, err := parseIP(tc.field, tc.in)
		if got := kind(err); got != tc.want {
			t.Errorf("parseIP(%s, %q) = %v, want %q", tc.field, tc.in, err, tc.want)
		}
		if err == nil && ip.String() != tc.in {
			t.Errorf("parseIP(%s, %q) = %v", tc.field, tc.in, ip)
		}
	}
}

func TestRealm(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"lab", ""}, {"lab-1", ""}, {"1", ""}, {strings.Repeat("a", 63), ""},
		{strings.Repeat("a", 64), "field:realm"}, {"", "field:realm"},
		// Realms have no character set yet.
		{"lab a", "undecided/D-16: realm"}, {"Lab", "undecided/D-16: realm"},
		{"lab_a", "undecided/D-16: realm"}, {"-lab", "undecided/D-16: realm"},
		{"lab-", "undecided/D-16: realm"}, {"lab.a", "undecided/D-16: realm"},
		{strings.Repeat("é", 63), "undecided/D-16: realm"},
		{strings.Repeat("é", 64), "field:realm"},
	} {
		if got := kind(ParseRealm(tc.in)); got != tc.want {
			t.Errorf("ParseRealm(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestKamailioSetIDRange(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{
		{1, ""}, {2147483647, ""},
		{0, "field:kamailioSetID"}, {-1, "field:kamailioSetID"},
		// Set ids are int32: Kamailio reports them as signed ints.
		{2147483648, "field:kamailioSetID"}, {4294967295, "field:kamailioSetID"},
		{4294967296, "field:kamailioSetID"},
	} {
		id, err := parseSetID(tc.in)
		if got := kind(err); got != tc.want {
			t.Errorf("parseSetID(%d) = %v, want %q", tc.in, err, tc.want)
		}
		if err == nil && int64(id) != tc.in {
			t.Errorf("parseSetID(%d) = %d", tc.in, id)
		}
	}
}

func TestAuthority(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"dra", ""}, {"baseline", ""}, {"", "field:authority"},
		{"other", "field:authority"}, {"DRA", "field:authority"},
	} {
		a, err := parseAuthority(tc.in)
		if got := kind(err); got != tc.want {
			t.Errorf("parseAuthority(%q) = %v, want %q", tc.in, err, tc.want)
		}
		if err == nil && string(a) != tc.in {
			t.Errorf("parseAuthority(%q) = %q", tc.in, a)
		}
	}
}

// rawLabA1 is labA1 as input.
func rawLabA1() RawBlock {
	return RawBlock{
		Realm:         "lab",
		LocalIP:       "10.77.0.11",
		AdvertisedIP:  "10.77.0.11",
		MediaFirst:    20000,
		MediaLast:     20255,
		GateIngress:   RawListener{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001},
		RelayBackend:  RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
		KamailioSetID: 1,
		Authority:     "dra",
	}
}

func TestParseBlockRejectVectors(t *testing.T) {
	if b, err := ParseBlock(rawLabA1()); err != nil || b != labA1() {
		t.Fatalf("ParseBlock(lab-a-1) = %+v, %v", b, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*RawBlock)
		// given, if set, is a name to check against the valid block.
		given, want string
	}{
		{"localIP not canonical", func(r *RawBlock) { r.LocalIP, r.GateIngress.BindIP = "10.77.0.011", "10.77.0.011" }, "", "field:localIP"},
		{"advertisedIP not canonical", func(r *RawBlock) { r.AdvertisedIP = "10.077.0.11" }, "", "undecided/D-15: advertisedIP"},
		{"localIP wildcard", func(r *RawBlock) { r.LocalIP, r.GateIngress.BindIP = "0.0.0.0", "0.0.0.0" }, "", "field:localIP"},
		{"advertisedIP wildcard", func(r *RawBlock) { r.AdvertisedIP = "0.0.0.0" }, "", "field:advertisedIP"},
		{"IPv6", func(r *RawBlock) {
			r.LocalIP, r.AdvertisedIP, r.GateIngress.BindIP = "2001:db8::11", "2001:db8::11", "2001:db8::11"
		}, "", "field:localIP"},
		{"no realm", func(r *RawBlock) { r.Realm = "" }, "", "field:realm"},
		{"realm of 64", func(r *RawBlock) { r.Realm = strings.Repeat("a", 64) }, "", "field:realm"},
		{"blank in realm", func(r *RawBlock) { r.Realm = "lab a" }, "", "undecided/D-16: realm"},
		{"odd first, even last", func(r *RawBlock) { r.MediaFirst, r.MediaLast = 20001, 20004 }, "", "field:mediaFirst"},
		{"even last", func(r *RawBlock) { r.MediaLast = 20254 }, "", "field:mediaLast"},
		{"width 2", func(r *RawBlock) { r.MediaLast = 20001 }, "", "field:mediaLast"},
		{"width 6", func(r *RawBlock) { r.MediaLast = 20005 }, "", "field:mediaLast"},
		{"last over 65535", func(r *RawBlock) { r.MediaFirst, r.MediaLast = 65534, 65537 }, "", "field:mediaLast"},
		{"first 0", func(r *RawBlock) { r.MediaFirst, r.MediaLast = 0, 3 }, "", "field:mediaFirst"},
		{"last below first", func(r *RawBlock) { r.MediaFirst, r.MediaLast = 20004, 20003 }, "", "field:mediaLast"},
		{"gate over TCP", func(r *RawBlock) { r.GateIngress.Transport = "TCP" }, "", "field:gateIngress.transport"},
		{"gate over lower case udp", func(r *RawBlock) { r.GateIngress.Transport = "udp" }, "", "field:gateIngress.transport"},
		{"gate on another IP", func(r *RawBlock) { r.GateIngress.BindIP = "10.77.0.12" }, "", "field:gateIngress.bindIP"},
		{"backend off loopback", func(r *RawBlock) { r.RelayBackend.BindIP = "10.77.0.11" }, "", "field:relayBackend.bindIP"},
		{"backend over UDP", func(r *RawBlock) { r.RelayBackend.Transport = "UDP" }, "", "field:relayBackend.transport"},
		{"set id 0", func(r *RawBlock) { r.KamailioSetID = 0 }, "", "field:kamailioSetID"},
		{"set id 4294967295", func(r *RawBlock) { r.KamailioSetID = 4294967295 }, "", "field:kamailioSetID"},
		{"other authority", func(r *RawBlock) { r.Authority = "other" }, "", "field:authority"},
		{"name in upper case", nil, "ep-0CB72C033CCEC166614DD336", "field:name"},
		{"another block's name", nil, "ep-0cb72c033ccec166614dd337", "field:name"},
	} {
		r := rawLabA1()
		if tc.edit != nil {
			tc.edit(&r)
		}
		b, err := ParseBlock(r)
		if tc.given != "" && err == nil {
			err = CheckName(tc.given, b)
		}
		if got := kind(err); got != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestParseBlockEntry(t *testing.T) {
	// lab-a-1 advertised on another address, so that the two IPs differ.
	want := labA1()
	want.AdvertisedIP = netip.MustParseAddr("192.0.2.11")
	spec := v1alpha1.EndpointOwnershipSpec{Realm: "lab", LocalIP: "10.77.0.11"}
	entry := v1alpha1.BlockEntry{Name: DeviceName(want), AdvertisedIP: "192.0.2.11", MediaFirst: 20000, MediaLast: 20255,
		GateIngress:   v1alpha1.ListenerSpec{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001},
		RelayBackend:  v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
		KamailioSetID: 1, Authority: "dra"}
	if b, err := ParseBlockEntry(spec, entry); err != nil || b != want {
		t.Fatalf("ParseBlockEntry = %+v, %v; want %+v", b, err, want)
	}
	for _, tc := range []struct {
		name string
		edit func(*v1alpha1.BlockEntry)
		want string
	}{
		{"name of another block", func(e *v1alpha1.BlockEntry) { e.Name = "ep-0cb72c033ccec166614dd336" }, "field:name"},
		{"invalid field and no name", func(e *v1alpha1.BlockEntry) { e.MediaLast, e.Name = 20254, "" }, "field:mediaLast"},
	} {
		e := entry
		tc.edit(&e)
		_, err := ParseBlockEntry(spec, e)
		if got := kind(err); got != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestMediaWidth(t *testing.T) {
	for _, tc := range []struct {
		first, last int64
		want        string
	}{
		{20000, 20003, ""}, {20000, 20007, ""}, {2, 5, ""}, {65532, 65535, ""},
		{20000, 20001, "field:mediaLast"},
		{20000, 20005, "field:mediaLast"},
		{65534, 65535, "field:mediaLast"},
		{20001, 20004, "field:mediaFirst"},
		{20000, 20000, "field:mediaLast"},
		{20004, 20003, "field:mediaLast"},
		{-2, 1, "field:mediaFirst"},
		{65536, 65539, "field:mediaFirst"},
		{65532, 65539, "field:mediaLast"},
	} {
		r := rawLabA1()
		r.MediaFirst, r.MediaLast = tc.first, tc.last
		b, err := ParseBlock(r)
		if got := kind(err); got != tc.want {
			t.Errorf("media %d to %d: %v, want %q", tc.first, tc.last, err, tc.want)
		}
		if err == nil && (int64(b.MediaFirst) != tc.first || int64(b.MediaLast) != tc.last) {
			t.Errorf("media %d to %d: got %d to %d", tc.first, tc.last, b.MediaFirst, b.MediaLast)
		}
	}
}

func TestListenerPortBoundsUndecided(t *testing.T) {
	// Listener ports have no settled range; 0 and 65536 must not pass, nor
	// wrap around in a uint16.
	for _, tc := range []struct {
		port      int64
		undecided bool
	}{{1, false}, {65535, false}, {0, true}, {65536, true}, {-1, true}, {65537, true}} {
		for _, name := range []string{"gateIngress", "relayBackend"} {
			r := rawLabA1()
			l := map[string]*RawListener{"gateIngress": &r.GateIngress, "relayBackend": &r.RelayBackend}[name]
			l.Port = tc.port
			want := ""
			if tc.undecided {
				want = "undecided/D-18: " + name + ".port"
			}
			b, err := ParseBlock(r)
			port := map[string]uint16{"gateIngress": b.GateIngress.Port, "relayBackend": b.RelayBackend.Port}[name]
			if got := kind(err); got != want || err == nil && int64(port) != tc.port {
				t.Errorf("%s port %d: %d, %v; want %q", name, tc.port, port, err, want)
			}
		}
	}
}

func TestParseBlockPrefersFieldErrors(t *testing.T) {
	// A block that breaks a settled rule is rejected however the open
	// questions are answered.
	for _, tc := range []struct {
		name string
		edit func(*RawBlock)
		want string
	}{
		{"undecided only", func(r *RawBlock) { r.Realm, r.GateIngress.Port = "Lab", 0 }, "undecided/D-16: realm"},
		{"undecided address, bad media", func(r *RawBlock) { r.AdvertisedIP, r.MediaLast = "10.077.0.11", 20001 }, "field:mediaLast"},
		{"undecided realm, bad set id", func(r *RawBlock) { r.Realm, r.KamailioSetID = "Lab", 0 }, "field:kamailioSetID"},
		{"undecided localIP, gate on it", func(r *RawBlock) { r.LocalIP, r.GateIngress.BindIP = "224.0.0.1", "224.0.0.1" }, "undecided/P-5: localIP"},
	} {
		r := rawLabA1()
		tc.edit(&r)
		if _, err := ParseBlock(r); kind(err) != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestParseBlockUndecidedAddresses(t *testing.T) {
	for _, ip := range []string{"0.1.2.3", "127.0.0.1", "169.254.1.1", "224.0.0.1"} {
		local, advertised := rawLabA1(), rawLabA1()
		local.LocalIP, local.GateIngress.BindIP = ip, ip
		advertised.AdvertisedIP = ip
		if _, err := ParseBlock(local); kind(err) != "undecided/P-5: localIP" {
			t.Errorf("localIP %s: %v", ip, err)
		}
		if _, err := ParseBlock(advertised); kind(err) != "undecided/P-5: advertisedIP" {
			t.Errorf("advertisedIP %s: %v", ip, err)
		}
	}
}
