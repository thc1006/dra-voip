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
	"strings"
	"testing"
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
		if got := kind(parseRealm(tc.in)); got != tc.want {
			t.Errorf("parseRealm(%q) = %q, want %q", tc.in, got, tc.want)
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
		// The type and upper bound of set ids are open.
		{2147483648, "undecided/D-17: kamailioSetID"}, {4294967295, "undecided/D-17: kamailioSetID"},
		{4294967296, "undecided/D-17: kamailioSetID"},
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
