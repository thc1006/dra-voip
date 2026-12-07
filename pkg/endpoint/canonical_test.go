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
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// labA1 is block 1 of worker-a in the lab.
func labA1() Block {
	local := netip.MustParseAddr("10.77.0.11")
	return Block{
		Realm:         "lab",
		LocalIP:       local,
		AdvertisedIP:  local,
		MediaFirst:    20000,
		MediaLast:     20255,
		GateIngress:   Listener{Transport: "UDP", BindIP: local, Port: 25001},
		RelayBackend:  Listener{Transport: "TCP", BindIP: netip.MustParseAddr("127.0.0.1"), Port: 26001},
		KamailioSetID: 1,
		Authority:     AuthorityDRA,
	}
}

func TestCanonicalBytesLAB_A1(t *testing.T) {
	// printf '%s\n' dra-voip-block-v2 realm=lab ... authority=dra | sha256sum
	// gives 0cb72c033ccec166614dd33608ee2e41454ef9ebcf0869413838d75823e368c0.
	want := "dra-voip-block-v2\n" +
		"realm=lab\n" +
		"localIP=10.77.0.11\n" +
		"advertisedIP=10.77.0.11\n" +
		"media=udp:20000-20255\n" +
		"gateIngress=udp:10.77.0.11:25001\n" +
		"relayBackend=tcp:127.0.0.1:26001\n" +
		"kamailioSetID=1\n" +
		"authority=dra\n"
	b := labA1()
	if got := string(CanonicalBytes(b)); got != want {
		t.Errorf("CanonicalBytes:\n%q\nwant\n%q", got, want)
	}
	if got, want := DeviceName(b), "ep-0cb72c033ccec166614dd336"; got != want {
		t.Errorf("DeviceName = %q, want %q", got, want)
	}
}

func TestCanonicalBytesLargestSetID(t *testing.T) {
	// printf '%s\n' ... kamailioSetID=2147483647 authority=dra | sha256sum
	// gives 21b2f8eb88af52059ccd5338c39053c64fab330bb046dbaf85f826489439057c.
	b := labA1()
	b.KamailioSetID = math.MaxInt32
	if got := string(CanonicalBytes(b)); !strings.Contains(got, "\nkamailioSetID=2147483647\nauthority=dra\n") {
		t.Errorf("CanonicalBytes:\n%q", got)
	}
	if got, want := DeviceName(b), "ep-21b2f8eb88af52059ccd5338"; got != want {
		t.Errorf("DeviceName = %q, want %q", got, want)
	}
}

func TestNameIgnoresNodeRetiredDriver(t *testing.T) {
	// The name covers exactly these fields: no node name, retired flag or
	// driver name, which can change while the block stays the same.
	want := []string{
		"Authority", "GateIngress", "KamailioSetID", "LocalIP", "AdvertisedIP",
		"MediaFirst", "MediaLast", "Realm", "RelayBackend",
	}
	var got []string
	for f := range reflect.TypeFor[Block]().Fields() {
		got = append(got, f.Name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("Block fields = %v, want %v", got, want)
	}
}

func TestCheckName(t *testing.T) {
	b := labA1()
	if err := CheckName("ep-0cb72c033ccec166614dd336", b); err != nil {
		t.Errorf("CheckName(computed name) = %v, want nil", err)
	}
	for _, given := range []string{
		"ep-0CB72C033CCEC166614DD336",  // upper case hex
		"ep-0cb72c033ccec166614dd337",  // well formed, another block's
		"ep-0cb72c033ccec166614dd33",   // short
		"ep-0cb72c033ccec166614dd3360", // long
		"EP-0cb72c033ccec166614dd336",
		"",
	} {
		err := CheckName(given, b)
		fe, ok := errors.AsType[*FieldError](err)
		if !ok || fe.Field != "name" {
			t.Errorf("CheckName(%q) = %v, want a *FieldError for name", given, err)
		}
	}
}

func TestIsDeviceName(t *testing.T) {
	for s, want := range map[string]bool{
		"ep-0123456789abcdef01234567":  true,
		"ep-0123456789ABCDEF01234567":  false,
		"ep-0123456789abcdef0123456":   false,
		"ep-0123456789abcdef012345678": false,
		"re-0123456789abcdef01234567":  false,
	} {
		if IsDeviceName(s) != want {
			t.Errorf("IsDeviceName(%q) = %v", s, !want)
		}
	}
}
