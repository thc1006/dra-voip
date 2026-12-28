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

package v1alpha1

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation/field"
)

const (
	apCRD       = crdDir + "addresspartitions.yaml"
	msgAPName   = "metadata.name must be <realm>.<advertisedIP>"
	msgAPFixed  = "realm and advertisedIP cannot change"
	msgRanges   = "ranges can only be appended, and a range can only become retired"
	msgOverlap  = "two ranges in effect cannot overlap"
	msgRevoked  = "a range that another record had needs a revocationRef"
	msgAPRange  = "the range must end above its start and hold a multiple of 4 ports"
	partRecordA = "lab.10.77.0.11"
	partRecordB = "lab.10.77.0.12"
)

func partition() AddressPartition {
	return AddressPartition{
		APIVersion: "dra.voip/v1alpha1", Kind: "AddressPartition",
		Name: "lab.192.0.2.10",
		Spec: AddressPartitionSpec{Realm: "lab", AdvertisedIP: "192.0.2.10",
			Ranges: []AddressRange{{First: 20000, Last: 20255, Record: partRecordA}}},
	}
}

func addRange(r AddressRange) func(*AddressPartition) {
	return func(p *AddressPartition) { p.Spec.Ranges = append(p.Spec.Ranges, r) }
}

func TestAddressPartitionStructure(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	checkFields(t, apCRD, partition, []fieldCase{
		{"no ranges", "spec.ranges", nil, field.ErrorTypeRequired, ""},
		{"odd first", "spec.ranges.0.first", int64(20001), field.ErrorTypeInvalid, ""},
		{"last 65536", "spec.ranges.0.last", int64(65536), field.ErrorTypeInvalid, ""},
		{"no record", "spec.ranges.0.record", nil, field.ErrorTypeRequired, ""},
		{"record 79", "spec.ranges.0.record", long(79), "", ""},
		{"record 80", "spec.ranges.0.record", long(80), field.ErrorTypeTooLong, ""},
		{"empty reference", "spec.ranges.0.revocationRef", "", field.ErrorTypeTooShort, ""},
		{"reference 512", "spec.ranges.0.revocationRef", long(512), "", ""},
		{"reference 513", "spec.ranges.0.revocationRef", long(513), field.ErrorTypeTooLong, ""},
	})
}

func TestAddressPartitionRules(t *testing.T) {
	none := func(*AddressPartition) {}
	retire := func(p *AddressPartition) { p.Spec.Ranges[0].Retired = true }
	inB := AddressRange{First: 20000, Last: 20255, Record: partRecordB}
	revoked := inB
	revoked.RevocationRef = "ingress-1"
	refer := func(p *AddressPartition) { p.Spec.Ranges[0].RevocationRef = "ingress-1" }
	runRules(t, apCRD, partition, []ruleCase[AddressPartition]{
		{"other name", nil, func(p *AddressPartition) { p.Name = "lab.192.0.2.11" }, msgAPName, true},
		{"address with a zero", nil, func(p *AddressPartition) { p.Spec.AdvertisedIP = "192.0.2.010" },
			"advertisedIP must be a canonical IPv4 address other than 0.0.0.0", true},
		{"address 0.0.0.0", nil, func(p *AddressPartition) { p.Name, p.Spec.AdvertisedIP = "lab.0.0.0.0", "0.0.0.0" },
			"advertisedIP must be a canonical IPv4 address other than 0.0.0.0", true},
		{"other realm", none, func(p *AddressPartition) { p.Spec.Realm = "demo" }, msgAPFixed, true},
		{"three ports", nil, func(p *AddressPartition) { p.Spec.Ranges[0].Last = 20002 }, msgAPRange, true},
		{"end below the start", nil, func(p *AddressPartition) { p.Spec.Ranges[0].Last = 19999 }, msgAPRange, true},
		{"append", none, addRange(AddressRange{First: 20256, Last: 20511, Record: partRecordB}), msgRanges, false},
		{"retire", none, retire, msgRanges, false},
		{"drop a range", none, func(p *AddressPartition) { p.Spec.Ranges = []AddressRange{} }, msgRanges, true},
		{"end a range earlier", none, func(p *AddressPartition) { p.Spec.Ranges[0].Last = 20251 }, msgRanges, true},
		{"start a range later", none, func(p *AddressPartition) { p.Spec.Ranges[0].First = 20004 }, msgRanges, true},
		{"take a range over", none, func(p *AddressPartition) { p.Spec.Ranges[0].Record = partRecordB }, msgRanges, true},
		{"add a reference", none, refer, msgRanges, true},
		{"change a reference", refer, func(p *AddressPartition) { p.Spec.Ranges[0].RevocationRef = "ingress-2" }, msgRanges, true},
		{"undo a retirement", retire, func(p *AddressPartition) { p.Spec.Ranges[0].Retired = false }, msgRanges, true},
		{"next to it", nil, addRange(AddressRange{First: 20256, Last: 20259, Record: partRecordB}), msgOverlap, false},
		{"below it", nil, addRange(AddressRange{First: 19744, Last: 19999, Record: partRecordB}), msgOverlap, false},
		{"last ports overlap", nil, addRange(AddressRange{First: 20252, Last: 20259, Record: partRecordB}), msgOverlap, true},
		{"one inside the other", nil, addRange(AddressRange{First: 20100, Last: 20103, Record: partRecordA}), msgOverlap, true},
		{"over a retired one", retire, addRange(revoked), msgOverlap, false},
		{"over a retired one of another record", retire, addRange(inB), msgRevoked, true},
		{"next to a retired one of another record", retire, addRange(AddressRange{First: 20256, Last: 20511, Record: partRecordB}), msgRevoked, false},
		{"with a reference", retire, addRange(revoked), msgRevoked, false},
		{"over a retired one of its own", retire, addRange(AddressRange{First: 20000, Last: 20255, Record: partRecordA}), msgRevoked, false},
	})
}

// TestAddressPartitionFull checks that the rules stay within the API
// server's cost limits with as many ranges as an object holds.
func TestAddressPartitionFull(t *testing.T) {
	p := partition()
	p.Spec.Ranges = nil
	for i := range int64(256) {
		p.Spec.Ranges = append(p.Spec.Ranges, AddressRange{First: 20000 + 4*i, Last: 20003 + 4*i, Record: partRecordA,
			RevocationRef: strings.Repeat("a", 512)})
	}
	old := toMap(t, &p)
	next := partition()
	next.Spec.Ranges = slices.Clone(p.Spec.Ranges)
	next.Spec.Ranges[255].Retired = true
	if errs := validate(t, apCRD, toMap(t, &next), old); len(errs) > 0 {
		t.Errorf("256 ranges: %v", errs)
	}
	addRange(AddressRange{First: 40000, Last: 40003, Record: partRecordA})(&next)
	if errs := validate(t, apCRD, toMap(t, &next), nil); !errorAt(errs, field.ErrorTypeTooMany, "spec.ranges") {
		t.Errorf("257 ranges: %v, want too many", errs)
	}
}

func TestAddressPartitionHas(t *testing.T) {
	s := AddressPartitionSpec{Ranges: []AddressRange{
		{First: 20000, Last: 20255, Record: partRecordA},
		{First: 20256, Last: 20511, Record: partRecordA},
		{First: 20512, Last: 20767, Record: partRecordA, Retired: true},
	}}
	for _, c := range []struct {
		name        string
		record      string
		first, last int64
		want        bool
	}{
		{"whole range", partRecordA, 20000, 20255, true},
		{"part of a range", partRecordA, 20004, 20007, true},
		{"another record's", partRecordB, 20000, 20255, false},
		{"one port past the end", partRecordA, 20256, 20512, false},
		{"over two ranges", partRecordA, 20000, 20511, false},
		{"retired", partRecordA, 20512, 20767, false},
	} {
		if got := s.Has(c.record, c.first, c.last); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if got := AddressPartitionName("lab", "192.0.2.10"); got != partition().Name {
		t.Errorf("name %s, want %s", got, partition().Name)
	}
}
