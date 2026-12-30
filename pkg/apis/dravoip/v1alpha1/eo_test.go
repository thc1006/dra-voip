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
	"cmp"
	"fmt"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

const (
	crdDir = "../../../../deployments/helm/dra-voip/crds/"
	eoCRD  = crdDir + "endpointownerships.yaml"
	reCRD  = crdDir + "relayepochs.yaml"
)

func lab() EndpointOwnership {
	return EndpointOwnership{
		APIVersion: "dra.voip/v1alpha1", Kind: "EndpointOwnership",
		Name: "lab.10.77.0.11",
		Spec: EndpointOwnershipSpec{
			Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4",
			Blocks: []BlockEntry{labBlock(0)},
			Owners: []Owner{owner(1, "enroll")},
		},
		Status: EndpointOwnershipStatus{
			Generation: 1, TxnID: hex32, WriterIncarnation: 1, BootNonce: hex32, WriteID: hex32,
			WitnessRequest: WitnessRequest{Nonce: hex32, SetIDs: []int32{1}},
			Witness: Witness{Nonce: hex32, Source: "none", ReadTime: "2026-12-07T08:00:01Z",
				Counts: []WitnessCount{{SetID: 1, ClaimUID: uid, Epoch: hex32}}},
			Conflicts: []Conflict{{NodeName: "worker-b", MachineUUID: uid, BootNonce: hex32,
				Reason: "machine", At: "2026-12-07T08:00:02Z"}},
		},
	}
}

const (
	hex32 = "0123456789abcdef0123456789abcdef"
	uid   = "5f0c3c2e-7c1e-4bb4-9d7e-3a0e1b2c4d5e"
)

// labBlock(0) is block 1 of worker-a; others take ports and set ids after it.
func labBlock(i int) BlockEntry {
	b := BlockEntry{
		Name: "ep-0cb72c033ccec166614dd336", AdvertisedIP: "10.77.0.11",
		MediaFirst: 20000, MediaLast: 20255,
		GateIngress:   ListenerSpec{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001 + int32(i)},
		RelayBackend:  ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001 + int32(i)},
		KamailioSetID: 1 + int32(i), Authority: "dra",
	}
	if i > 0 {
		b.Name = fmt.Sprintf("ep-%024x", i)
		b.MediaFirst, b.MediaLast = 40000+4*int64(i), 40003+4*int64(i)
	}
	return b
}

func owner(incarnation int64, reason string) Owner {
	return Owner{
		MachineUUID: "6a2f41a3-c54c-fce8-32d2-0324e1c32e22", NodeName: "worker-a",
		Incarnation: incarnation, Reason: reason, At: "2026-12-07T08:00:00Z",
	}
}

func retired(i int) RetiredBlock { return RetiredBlock{Name: labBlock(i).Name, Clean: true} }

func conflict(int) Conflict { return lab().Status.Conflicts[0] }

func toMap(t *testing.T, obj any) map[string]any {
	t.Helper()
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// set puts v at path, as in spec.blocks.0.name; a nil v deletes the field.
func set(obj any, path string, v any) {
	k, rest, more := strings.Cut(path, ".")
	switch c := obj.(type) {
	case map[string]any:
		switch {
		case more:
			set(c[k], rest, v)
		case v == nil:
			delete(c, k)
		default:
			c[k] = v
		}
	case []any:
		n, _ := strconv.Atoi(k)
		if more {
			set(c[n], rest, v)
		} else {
			c[n] = v
		}
	}
}

// list returns the unstructured form of f(0) to f(n-1).
func list[T any](t *testing.T, n int, f func(int) T) []any {
	l := make([]any, n)
	for i := range n {
		v := f(i)
		if reflect.TypeFor[T]().Kind() == reflect.Struct {
			l[i] = toMap(t, &v)
		} else {
			l[i] = v
		}
	}
	return l
}

var index = regexp.MustCompile(`\.(\d+)`)

type fieldCase struct {
	name, path string
	value      any             // nil deletes the field
	want       field.ErrorType // "": no error at the field
	at         string          // the field, if not path
}

// checkFields validates base(), which must be valid, and then base() with
// one field changed per case. A case that wants no error fails on an error
// at the field or below it.
func checkFields[T any](t *testing.T, file string, base func() T, cases []fieldCase) {
	b := base()
	if errs := validate(t, file, toMap(t, &b), nil); len(errs) > 0 {
		t.Fatalf("valid %T: %v", b, errs)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := base()
			obj := toMap(t, &b)
			set(obj, c.path, c.value)
			at := cmp.Or(c.at, index.ReplaceAllString(c.path, "[$1]"))
			errs := validate(t, file, obj, nil)
			if c.want != "" && !errorAt(errs, c.want, at) || c.want == "" && errorBelow(errs, at) {
				t.Errorf("want %q at %s, got %v", c.want, at, errs)
			}
		})
	}
}

func errorBelow(errs field.ErrorList, path string) bool {
	for _, e := range errs {
		if e.Field == path || strings.HasPrefix(e.Field, path+".") || strings.HasPrefix(e.Field, path+"[") {
			return true
		}
	}
	return false
}

func TestEOStructure(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	enrolled := owner(1, "enroll")
	owners := func(n int) []any {
		return list(t, n, func(i int) Owner { return owner(1, map[bool]string{true: "enroll", false: "reenroll"}[i == 0]) })
	}
	const (
		required = field.ErrorTypeRequired
		tooLong  = field.ErrorTypeTooLong
		tooMany  = field.ErrorTypeTooMany
		invalid  = field.ErrorTypeInvalid
		enum     = field.ErrorTypeNotSupported
		ok       = field.ErrorType("")
	)
	checkFields(t, eoCRD, lab, []fieldCase{
		{"spec required", "spec", nil, required, ""},
		{"realm 63", "spec.realm", long(63), ok, ""},
		{"realm 64", "spec.realm", long(64), tooLong, ""},
		{"localIP 15", "spec.localIP", "255.255.255.255", ok, ""},
		{"localIP 16", "spec.localIP", "255.255.255.2550", tooLong, ""},
		{"ipFamily IPv6", "spec.ipFamily", "IPv6", enum, ""},
		{"256 blocks", "spec.blocks", list(t, 256, labBlock), ok, ""},
		{"257 blocks", "spec.blocks", list(t, 257, labBlock), tooMany, ""},
		{"block name twice", "spec.blocks", list(t, 2, func(int) BlockEntry { return labBlock(0) }), field.ErrorTypeDuplicate, "spec.blocks[1]"},
		{"block name 28", "spec.blocks.0.name", "ep-0cb72c033ccec166614dd3360", tooLong, ""},
		{"block name upper case", "spec.blocks.0.name", "ep-0CB72C033CCEC166614DD336", invalid, ""},
		{"block without name", "spec.blocks.0.name", nil, required, ""},
		{"advertisedIP 15", "spec.blocks.0.advertisedIP", "255.255.255.255", ok, ""},
		{"advertisedIP 16", "spec.blocks.0.advertisedIP", "255.255.255.2550", tooLong, ""},
		{"mediaFirst odd", "spec.blocks.0.mediaFirst", int64(20001), invalid, ""},
		{"mediaFirst 0", "spec.blocks.0.mediaFirst", int64(0), invalid, ""},
		{"mediaLast 65536", "spec.blocks.0.mediaLast", int64(65536), invalid, ""},
		{"mediaFirst 65536", "spec.blocks.0.mediaFirst", int64(65536), invalid, ""},
		{"mediaLast 0", "spec.blocks.0.mediaLast", int64(0), invalid, ""},
		{"media 20000 to 20001", "spec.blocks.0.mediaLast", int64(20001), invalid, "spec.blocks[0]"},
		{"media 20000 to 20005", "spec.blocks.0.mediaLast", int64(20005), invalid, "spec.blocks[0]"},
		{"media 20000 to 19999", "spec.blocks.0.mediaLast", int64(19999), invalid, "spec.blocks[0]"},
		{"media 20000 to 20003", "spec.blocks.0.mediaLast", int64(20003), ok, "spec.blocks[0]"},
		{"gate over TCP", "spec.blocks.0.gateIngress.transport", "TCP", enum, ""},
		{"gate bindIP 15", "spec.blocks.0.gateIngress.bindIP", "255.255.255.255", ok, ""},
		{"gate bindIP 16", "spec.blocks.0.gateIngress.bindIP", "255.255.255.2550", tooLong, ""},
		{"gate without port", "spec.blocks.0.gateIngress.port", nil, required, ""},
		{"backend over UDP", "spec.blocks.0.relayBackend.transport", "UDP", enum, ""},
		{"backend bindIP 16", "spec.blocks.0.relayBackend.bindIP", "127.000.000.0001", tooLong, ""},
		{"backend on localIP", "spec.blocks.0.relayBackend.bindIP", "10.77.0.11", enum, ""},
		{"set id 0", "spec.blocks.0.kamailioSetID", int64(0), invalid, ""},
		{"authority other", "spec.blocks.0.authority", "other", enum, ""},
		{"no owners", "spec.owners", []any{}, field.ErrorTypeTooFew, ""},
		{"64 owners", "spec.owners", owners(64), ok, ""},
		{"65 owners", "spec.owners", owners(65), tooMany, ""},
		{"machineUUID 36", "spec.owners.0.machineUUID", long(36), ok, ""},
		{"machineUUID 37", "spec.owners.0.machineUUID", long(37), tooLong, ""},
		{"empty machineUUID", "spec.owners.0.machineUUID", "", field.ErrorTypeTooShort, ""},
		{"empty nodeName", "spec.owners.0.nodeName", "", field.ErrorTypeTooShort, ""},
		{"nodeName 253", "spec.owners.0.nodeName", long(253), ok, ""},
		{"nodeName 254", "spec.owners.0.nodeName", long(254), tooLong, ""},
		{"incarnation 0", "spec.owners.0.incarnation", int64(0), invalid, ""},
		{"reason other", "spec.owners.0.reason", "other", enum, ""},
		{"at 35", "spec.owners.0.at", "2026-12-07T08:00:00.123456789+08:00", ok, ""},
		{"at 36", "spec.owners.0.at", "2026-12-07T08:00:00.123456789+08:000", tooLong, ""},
		{"at not a time", "spec.owners.0.at", "yesterday", field.ErrorTypeTypeInvalid, ""},
		{"owner without at", "spec.owners.0.at", nil, required, ""},
		{"empty fencingRef", "spec.owners.0.fencingRef", "", field.ErrorTypeTooShort, ""},
		{"transfer with an empty fencingRef", "spec.owners", []any{toMap(t, &enrolled), map[string]any{
			"machineUUID": uid, "nodeName": "worker-b", "incarnation": int64(2), "reason": "transfer",
			"at": "2026-12-07T09:00:00Z", "fencingRef": ""}}, field.ErrorTypeTooShort, "spec.owners[1].fencingRef"},
		{"empty retired claims", "spec.owners.0.retiredClaimUIDs", []any{}, field.ErrorTypeTooFew, ""},
		{"fencingRef 512", "spec.owners.0.fencingRef", long(512), ok, ""},
		{"fencingRef 513", "spec.owners.0.fencingRef", long(513), tooLong, ""},
		{"256 retired claims", "spec.owners.0.retiredClaimUIDs", list(t, 256, func(int) string { return long(36) }), ok, ""},
		{"257 retired claims", "spec.owners.0.retiredClaimUIDs", list(t, 257, func(int) string { return long(36) }), tooMany, ""},
		{"node name with <", "spec.owners.0.nodeName", "worker<a", invalid, ""},
		{"fencingRef not ASCII", "spec.owners.0.fencingRef", "fence\u00e9", invalid, ""},
		{"retired claim UID with a backslash", "spec.owners.0.retiredClaimUIDs", []any{"a\\b"}, invalid, "spec.owners[0].retiredClaimUIDs[0]"},
		{"localIP with a control character", "spec.localIP", "10.77.0.1\n", invalid, ""},
		{"retired claim UID 37", "spec.owners.0.retiredClaimUIDs", []any{long(37)}, tooLong, "spec.owners[0].retiredClaimUIDs[0]"},
		{"txnID 32", "status.txnID", long(32), ok, ""},
		{"txnID 33", "status.txnID", long(33), tooLong, ""},
		{"txnID upper case", "status.txnID", strings.ToUpper(hex32), invalid, ""},
		{"bootNonce 33", "status.bootNonce", long(33), tooLong, ""},
		{"writeID 33", "status.writeID", long(33), tooLong, ""},
		{"request nonce 33", "status.witnessRequest.nonce", long(33), tooLong, ""},
		{"request without nonce", "status.witnessRequest.nonce", nil, required, ""},
		{"request nonce upper case", "status.witnessRequest.nonce", strings.ToUpper(hex32), invalid, ""},
		{"256 set ids", "status.witnessRequest.setIDs", list(t, 256, func(int) int32 { return 1 }), ok, ""},
		{"257 set ids", "status.witnessRequest.setIDs", list(t, 257, func(int) int32 { return 1 }), tooMany, ""},
		{"256 closed set ids", "status.witness.closedSetIDs", list(t, 256, func(int) int32 { return 1 }), ok, ""},
		{"257 closed set ids", "status.witness.closedSetIDs", list(t, 257, func(int) int32 { return 1 }), tooMany, ""},
		{"witness nonce 33", "status.witness.nonce", long(33), tooLong, ""},
		{"witness nonce upper case", "status.witness.nonce", strings.ToUpper(hex32), invalid, ""},
		{"witness source other", "status.witness.source", "other", enum, ""},
		{"witness source kamailio", "status.witness.source", WitnessSourceKamailio, ok, ""},
		{"witness source none", "status.witness.source", WitnessSourceNone, ok, ""},
		{"token 32", "status.witness.kamailioToken", long(32), ok, ""},
		{"token 33", "status.witness.kamailioToken", long(33), tooLong, ""},
		{"readTime 35", "status.witness.readTime", "2026-12-07T08:00:00.123456789+08:00", ok, ""},
		{"readTime 36", "status.witness.readTime", "2026-12-07T08:00:00.123456789+08:000", tooLong, ""},
		{"readTime not a time", "status.witness.readTime", "now", field.ErrorTypeTypeInvalid, ""},
		{"witness without readTime", "status.witness.readTime", nil, required, ""},
		{"witness without unattributed", "status.witness.unattributed", nil, required, ""},
		{"count claim UID 37", "status.witness.counts.0.claimUID", long(37), tooLong, ""},
		{"count epoch 33", "status.witness.counts.0.epoch", long(33), tooLong, ""},
		{"count without dialogs", "status.witness.counts.0.dialogs", nil, required, ""},
		{"256 counts", "status.witness.counts", list(t, 256, func(int) WitnessCount { return lab().Status.Witness.Counts[0] }), ok, ""},
		{"257 counts", "status.witness.counts", list(t, 257, func(int) WitnessCount { return lab().Status.Witness.Counts[0] }), tooMany, ""},
		{"token with &", "status.witness.kamailioToken", "a&b", invalid, ""},
		{"256 retired blocks", "status.retiredBlocks", list(t, 256, retired), ok, ""},
		{"257 retired blocks", "status.retiredBlocks", list(t, 257, retired), tooMany, ""},
		{"retired block twice", "status.retiredBlocks", list(t, 2, func(int) RetiredBlock { return retired(0) }), field.ErrorTypeDuplicate, "status.retiredBlocks[1]"},
		{"retired block name upper case", "status.retiredBlocks", []any{map[string]any{"name": strings.ToUpper(labBlock(0).Name), "clean": true}}, invalid, "status.retiredBlocks[0].name"},
		{"retired block name 28", "status.retiredBlocks", []any{map[string]any{"name": labBlock(0).Name + "0", "clean": true}}, tooLong, "status.retiredBlocks[0].name"},
		{"retired block without clean", "status.retiredBlocks", []any{map[string]any{"name": hex32}}, required, "status.retiredBlocks[0].clean"},
		{"128 conflicts", "status.conflicts", list(t, 128, conflict), ok, ""},
		{"129 conflicts", "status.conflicts", list(t, 129, conflict), tooMany, ""},
		{"conflict reason with a quote", "status.conflicts.0.reason", `say "no"`, invalid, ""},
		{"conflict node 253", "status.conflicts.0.nodeName", long(253), ok, ""},
		{"conflict node 254", "status.conflicts.0.nodeName", long(254), tooLong, ""},
		{"conflict machine 37", "status.conflicts.0.machineUUID", long(37), tooLong, ""},
		{"conflict bootNonce 33", "status.conflicts.0.bootNonce", long(33), tooLong, ""},
		{"conflict reason 64", "status.conflicts.0.reason", long(64), ok, ""},
		{"conflict reason 65", "status.conflicts.0.reason", long(65), tooLong, ""},
		{"conflict at 35", "status.conflicts.0.at", "2026-12-07T08:00:00.123456789+08:00", ok, ""},
		{"conflict at 36", "status.conflicts.0.at", "2026-12-07T08:00:00.123456789+08:000", tooLong, ""},
		{"conflict at not a time", "status.conflicts.0.at", "now", field.ErrorTypeTypeInvalid, ""},
		{"conflict without reason", "status.conflicts.0.reason", nil, required, ""},
	})
}

func TestEODefaults(t *testing.T) {
	l := lab()
	obj, noBlocks := toMap(t, &l), toMap(t, &l)
	set(noBlocks, "spec.blocks", nil)
	for _, o := range []map[string]any{obj, noBlocks} {
		if errs := validate(t, eoCRD, o, nil); len(errs) > 0 {
			t.Fatal(errs)
		}
	}
	spec := obj["spec"].(map[string]any)
	got := []any{spec["retired"], spec["conflictAck"], spec["blocks"].([]any)[0].(map[string]any)["retired"],
		noBlocks["spec"].(map[string]any)["blocks"]}
	if want := []any{false, int64(0), false, []any{}}; !reflect.DeepEqual(got, want) {
		t.Errorf("spec.retired, spec.conflictAck, blocks[0].retired, omitted blocks = %#v, want %#v", got, want)
	}
}

func TestEONumericBounds(t *testing.T) {
	values := []int64{-1, 0, 1, 2147483647, 2147483648}
	cases := func(paths []string, valid func(int64) bool) []fieldCase {
		var cs []fieldCase
		for _, p := range paths {
			for _, v := range values {
				c := fieldCase{fmt.Sprintf("%s %d", p, v), p, v, field.ErrorTypeInvalid, ""}
				if valid(v) {
					c.want = ""
				}
				cs = append(cs, c)
			}
		}
		return cs
	}
	count := func(v int64) bool { return v >= 0 }
	incarnation := func(v int64) bool { return v >= 1 && v <= 2147483647 }
	checkFields(t, eoCRD, lab, append(
		cases([]string{"spec.conflictAck", "status.generation", "status.witness.unattributed",
			"status.witness.counts.0.dialogs", "status.witness.counts.0.accepted", "status.witness.counts.0.establishing",
			"status.witness.counts.0.established", "status.witness.counts.0.terminalOutstanding"}, count),
		cases([]string{"spec.owners.0.incarnation", "status.writerIncarnation"}, incarnation)...))
	checkFields(t, reCRD, relayEpoch, cases([]string{"spec.incarnation"}, incarnation))
}

func TestWitnessSetIDInt32(t *testing.T) {
	closed := func() EndpointOwnership {
		e := lab()
		e.Status.Witness.Source, e.Status.Witness.KamailioToken = WitnessSourceKamailio, hex32
		e.Status.Witness.ClosedSetIDs = []int32{1}
		return e
	}
	var cases []fieldCase
	for _, p := range []string{"status.witnessRequest.setIDs.0", "status.witness.closedSetIDs.0", "status.witness.counts.0.setID"} {
		for _, v := range []int64{0, 1, 2147483647, 2147483648} {
			c := fieldCase{fmt.Sprintf("%s %d", p, v), p, v, field.ErrorTypeInvalid, ""}
			if v == 1 || v == 2147483647 {
				c.want = ""
			}
			cases = append(cases, c)
		}
	}
	checkFields(t, eoCRD, closed, cases)
}

func TestTypesMatchCRD(t *testing.T) {
	for file, typ := range map[string]reflect.Type{
		eoCRD: reflect.TypeFor[EndpointOwnership](),
		reCRD: reflect.TypeFor[RelayEpoch](),
		bqCRD: reflect.TypeFor[BlockQuarantine](),
		hrCRD: reflect.TypeFor[HolderRelease](),
		ctCRD: reflect.TypeFor[ControlTerm](),
		saCRD: reflect.TypeFor[SetAuthority](),
		rdCRD: reflect.TypeFor[RelayDrain](),
		rlCRD: reflect.TypeFor[Relay](),
		apCRD: reflect.TypeFor[AddressPartition](),
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		c, err := parseCRD(b)
		if err != nil {
			t.Fatal(err)
		}
		matchSchema(t, typ.Name(), typ, c.s)
	}
}

// matchSchema checks that typ and s have the same fields, recursively, with
// the same types, and that a field is required exactly when Go always
// writes it.
func matchSchema(t *testing.T, path string, typ reflect.Type, s *structuralschema.Structural) {
	want := map[reflect.Kind]string{reflect.Struct: "object", reflect.Slice: "array", reflect.String: "string",
		reflect.Int32: "integer", reflect.Int64: "integer", reflect.Bool: "boolean"}[typ.Kind()]
	// A Condition's time is a string in JSON and the schema.
	if typ == reflect.TypeFor[metav1.Time]() {
		if s == nil || s.Type != "string" {
			t.Errorf("%s: Go metav1.Time, schema not a string", path)
		}
		return
	}
	if s == nil {
		t.Errorf("%s: no schema for Go %s", path, typ)
		return
	}
	if s.Type != want {
		t.Errorf("%s: Go %s, schema type %q", path, typ, s.Type)
		return
	}
	// A Go int32 is format int32 in the schema and the other way round, with
	// bounds that keep a value from overflowing it.
	if v := s.ValueValidation; (v != nil && v.Format == "int32") != (typ.Kind() == reflect.Int32) {
		t.Errorf("%s: Go %s, schema format int32 %v", path, typ, v != nil && v.Format == "int32")
	}
	if v := s.ValueValidation; typ.Kind() == reflect.Int32 &&
		(v == nil || v.Minimum == nil || v.Maximum == nil || *v.Minimum < math.MinInt32 || *v.Maximum > math.MaxInt32) {
		t.Errorf("%s: Go int32 without int32 bounds in the schema", path)
	}
	switch typ.Kind() {
	case reflect.Slice:
		matchSchema(t, path+"[]", typ.Elem(), s.Items)
	case reflect.Struct:
		var required []string
		if s.ValueValidation != nil {
			required = s.ValueValidation.Required
		}
		seen := map[string]bool{}
		for f := range typ.Fields() {
			if f.Anonymous {
				continue
			}
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			seen[name] = true
			field := strings.TrimPrefix(path+"."+name, ".")
			p, ok := s.Properties[name]
			if !ok {
				t.Errorf("%s: not in the schema", field)
				continue
			}
			if req := slices.Contains(required, name); req == strings.Contains(opts, "omit") {
				t.Errorf("%s: required %v, json options %q", field, req, opts)
			}
			matchSchema(t, field, f.Type, &p)
		}
		for name := range s.Properties {
			// The embedded ObjectMeta is metadata, which a schema may bound.
			if !seen[name] && name != "metadata" {
				t.Errorf("%s.%s: no Go field", path, name)
			}
		}
	}
}
