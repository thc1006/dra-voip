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
	"fmt"
	"maps"
	"math"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	resourceapi "k8s.io/api/resource/v1"
)

func TestDevicesPerSlice(t *testing.T) {
	// Published devices carry taints.
	if DevicesPerSlice != resourceapi.ResourceSliceMaxDevicesWithAdvancedFeatures {
		t.Errorf("DevicesPerSlice = %d, want %d", DevicesPerSlice, resourceapi.ResourceSliceMaxDevicesWithAdvancedFeatures)
	}
}

func TestAttributesKeys(t *testing.T) {
	want := []resourceapi.QualifiedName{
		"advertisedIP", "authority", "gateIngressPort", "kamailioSetID", "localIP",
		"mediaFirst", "mediaLast", "realm", "relayBackendPort", "schema",
	}
	attrs := Attributes(labA1())
	if got := slices.Sorted(maps.Keys(attrs)); !slices.Equal(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
	// The driver's domain is implied; a key in it fails slice validation
	// from 1.38 on and keeps the whole pool unpublished.
	id := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	for k := range attrs {
		if strings.Contains(string(k), "/") || strings.HasPrefix(string(k), DriverName) {
			t.Errorf("key %q is qualified", k)
		}
		if !id.MatchString(string(k)) || len(k) > resourceapi.DeviceMaxIDLength {
			t.Errorf("key %q is not a C identifier of at most %d characters", k, resourceapi.DeviceMaxIDLength)
		}
	}
}

func TestAttributesValues(t *testing.T) {
	str := func(s string) resourceapi.DeviceAttribute { return resourceapi.DeviceAttribute{StringValue: &s} }
	num := func(n int64) resourceapi.DeviceAttribute { return resourceapi.DeviceAttribute{IntValue: &n} }
	want := map[resourceapi.QualifiedName]resourceapi.DeviceAttribute{
		"schema":           str("v2"),
		"realm":            str("lab"),
		"localIP":          str("10.77.0.11"),
		"advertisedIP":     str("10.77.0.11"),
		"mediaFirst":       num(20000),
		"mediaLast":        num(20255),
		"gateIngressPort":  num(25001),
		"relayBackendPort": num(26001),
		"kamailioSetID":    num(1),
		"authority":        str("dra"),
	}
	got := Attributes(labA1())
	for k, w := range want {
		if g := got[k]; !reflect.DeepEqual(g, w) {
			t.Errorf("%s = %s, want %s", k, describe(g), describe(w))
		}
	}
}

func describe(a resourceapi.DeviceAttribute) string {
	switch {
	case a.IntValue != nil:
		return fmt.Sprintf("int %d", *a.IntValue)
	case a.StringValue != nil:
		return "string " + *a.StringValue
	}
	return fmt.Sprintf("%+v", a)
}

// TestAttributesRoundTrip rebuilds the block from its attributes and the
// fixed parts of a block: UDP on localIP for the gate, TCP on 127.0.0.1 for
// the backend.
func TestAttributesRoundTrip(t *testing.T) {
	advertised := labA1()
	advertised.AdvertisedIP = netip.MustParseAddr("192.0.2.11")
	top := labA1()
	top.MediaFirst, top.MediaLast = 65532, 65535
	// Not valid while the bound of set ids is open, but in the vectors.
	bigSet := labA1()
	bigSet.KamailioSetID = math.MaxUint32
	for _, b := range []Block{advertised, top, bigSet} {
		attrs := Attributes(b)
		str := func(k resourceapi.QualifiedName) string {
			if attrs[k].StringValue == nil {
				t.Fatalf("%s is not a string", k)
			}
			return *attrs[k].StringValue
		}
		// num rejects values a conversion back to the Block's type would wrap.
		num := func(k resourceapi.QualifiedName, maxValue int64) int64 {
			if attrs[k].IntValue == nil {
				t.Fatalf("%s is not an int", k)
			}
			if n := *attrs[k].IntValue; n < 0 || n > maxValue {
				t.Errorf("%s = %d, outside 0 to %d", k, n, maxValue)
			}
			return *attrs[k].IntValue
		}
		local := netip.MustParseAddr(str("localIP"))
		got := Block{
			Realm:         str("realm"),
			LocalIP:       local,
			AdvertisedIP:  netip.MustParseAddr(str("advertisedIP")),
			MediaFirst:    uint16(num("mediaFirst", math.MaxUint16)),
			MediaLast:     uint16(num("mediaLast", math.MaxUint16)),
			GateIngress:   Listener{Transport: "UDP", BindIP: local, Port: uint16(num("gateIngressPort", math.MaxUint16))},
			RelayBackend:  Listener{Transport: "TCP", BindIP: loopback, Port: uint16(num("relayBackendPort", math.MaxUint16))},
			KamailioSetID: uint32(num("kamailioSetID", math.MaxUint32)),
			Authority:     Authority(str("authority")),
		}
		if got != b {
			t.Errorf("rebuilt %+v, want %+v", got, b)
		}
	}
}
